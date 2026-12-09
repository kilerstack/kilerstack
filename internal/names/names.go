// Package names holds every name that is derived from the product name:
// the env prefix, the Docker resource prefix, database names, Docker labels,
// notify channels and cookie names.
//
// By default the names are the kilerstack names. KILERSTACK_LEGACY_NAMES=growbase
// selects the names of the code base before the rename (GROWBASE_*, gb-<instance>-*,
// meta DB "growbase", ...). Use it to run kilerstack on data that growbase created:
// a database, container or volume with the old name keeps its name.
//
// The switch is read once, when the process starts. A value other than empty or
// "growbase" is an error that config.Load reports; kilerstack must not start with
// the wrong names, because it would create a second, empty set of databases.
package names

import (
	"fmt"
	"os"
	"strings"
)

// SwitchEnv selects the legacy names. The value "growbase" selects the old names.
const SwitchEnv = "KILERSTACK_LEGACY_NAMES"

// Set is one complete set of derived names.
type Set struct {
	Legacy  string // "" (kilerstack names) or "growbase"
	Product string // "kilerstack" or "growbase"

	EnvPrefix      string // "KILERSTACK_" or "GROWBASE_"
	ResourcePrefix string // "ks" or "gb": Docker resources are <prefix>-<instance>-*

	MetaDB         string // meta database
	TemplateDB     string // template database for new projects
	RealtimeMetaDB string // Realtime's own database

	MigrationsTable string // table in the meta DB that records applied migrations
	RequestLogTable string // table in net schema of every project DB

	RealtimeTenantSuffix string // Host suffix the gateway sends to Realtime: <ref>.<suffix>
	RealtimeSecretLabel  string // prefix of the HMAC label that derives the Realtime secrets
	RealtimeIssuer       string // "iss" claim of tokens for the Realtime tenant API

	NetChannel  string // NOTIFY channel of the pg_net shim
	CronChannel string // NOTIFY channel of the cron shim
	CronLock    string // text hashed into the cron advisory lock key

	LabelPrefix string // Docker label prefix: "<product>."

	SessionCookie string // admin session cookie, without "__Host-"

	AppName        string // Postgres application_name of the main connections
	StorageAppName string
	CronAppName    string
}

func build(legacy, product, resource string) *Set {
	return &Set{
		Legacy:               legacy,
		Product:              product,
		EnvPrefix:            strings.ToUpper(product) + "_",
		ResourcePrefix:       resource,
		MetaDB:               product,
		TemplateDB:           product + "_template",
		RealtimeMetaDB:       product + "_realtime",
		MigrationsTable:      product + "_migrations",
		RequestLogTable:      "_" + product + "_request_log",
		RealtimeTenantSuffix: "realtime." + product + ".internal",
		RealtimeSecretLabel:  product + "/realtime/",
		RealtimeIssuer:       product,
		NetChannel:           product + "_net",
		CronChannel:          product + "_cron",
		CronLock:             product + "_cron",
		LabelPrefix:          product + ".",
		SessionCookie:        product + "_session",
		AppName:              product,
		StorageAppName:       product + "-storage",
		CronAppName:          product + "_cron",
	}
}

// For returns the names for a switch value: "" or "growbase".
func For(legacy string) (*Set, error) {
	switch strings.ToLower(strings.TrimSpace(legacy)) {
	case "":
		return build("", "kilerstack", "ks"), nil
	case "growbase":
		return build("growbase", "growbase", "gb"), nil
	}
	return nil, fmt.Errorf("%s=%q: the only legacy value is \"growbase\"", SwitchEnv, legacy)
}

var (
	cur     *Set
	curErr  error
	envFrom = os.Getenv
)

func init() { cur, curErr = For(os.Getenv(SwitchEnv)) }

// Current returns the names of this process.
func Current() *Set {
	if cur == nil { // invalid switch: Check reports it, nothing may start
		s, _ := For("")
		return s
	}
	return cur
}

// Check reports an invalid KILERSTACK_LEGACY_NAMES value.
func Check() error { return curErr }

// Label returns the Docker label key "<product>.<key>".
func (s *Set) Label(key string) string { return s.LabelPrefix + key }

// Resource returns "<prefix>-<instance>-<parts...>".
func (s *Set) Resource(instance string, parts ...string) string {
	return strings.Join(append([]string{s.ResourcePrefix, instance}, parts...), "-")
}

// Rewrite changes the product name in text that kilerstack ships with the
// kilerstack names: embedded SQL and the Edge Functions main worker. With the
// default names it returns the text unchanged. A legacy run gets the text of the
// old code base byte for byte. That keeps the migration checksums and the config
// hash of the functions container equal, so the container is not recreated.
func (s *Set) Rewrite(text string) string {
	if s.Product == "kilerstack" {
		return text
	}
	return strings.NewReplacer(
		"kilerstack", s.Product,
		"KILERSTACK", strings.ToUpper(s.Product),
		"Kilerstack", strings.ToUpper(s.Product[:1])+s.Product[1:],
	).Replace(text)
}

// Getenv returns an environment variable. A KILERSTACK_* name falls back to the
// GROWBASE_* variable of the same name when the KILERSTACK_* one is empty or unset.
func Getenv(key string) string {
	v, _ := LookupEnv(key)
	return v
}

// LookupEnv is like os.LookupEnv with the GROWBASE_* fallback of Getenv.
func LookupEnv(key string) (string, bool) {
	return lookupEnv(envFrom, key)
}

func lookupEnv(get func(string) string, key string) (string, bool) {
	if v := get(key); v != "" {
		return v, true
	}
	if rest, ok := strings.CutPrefix(key, "KILERSTACK_"); ok {
		if v := get("GROWBASE_" + rest); v != "" {
			return v, true
		}
	}
	return "", false
}
