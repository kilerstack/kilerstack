package plugin

import (
	"regexp"
	"strconv"
	"strings"
)

// Every name a plugin owns comes from its id (docs/plugins.md, "Names a plugin owns").

var (
	idRe   = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	slugRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	// identRe is a plain lower-case SQL identifier (no quoting needed).
	identRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
)

const (
	maxIDLen   = 24
	maxSlugLen = 32
)

// ValidID reports whether s can be a plugin id: [a-z][a-z0-9-]{1,23}, no
// leading, trailing or double "-".
func ValidID(s string) bool { return len(s) >= 2 && len(s) <= maxIDLen && idRe.MatchString(s) }

// underscored is the id with "-" as "_" (the _id of the standard).
func underscored(id string) string { return strings.ReplaceAll(id, "-", "_") }

// SchemaName is the database schema of a plugin: plugin_<_id>.
func SchemaName(id string) string { return "plugin_" + underscored(id) }

// LoginName is the database login of a plugin in one project database:
// p_<ref>_pl_<_id>. dbName is p_<ref>, so this is <dbName>_pl_<_id>. The
// longest ref (30) and id (24) give 60 characters, under the 63 of Postgres.
func LoginName(dbName, id string) string { return dbName + "_pl_" + underscored(id) }

// FunctionName is the Edge Function name of a plugin function: <id>-<slug>.
func FunctionName(id, slug string) string { return id + "-" + slug }

// CronName is the cron job name: plugin:<id>:<name>.
func CronName(id, name string) string { return "plugin:" + id + ":" + name }

// functionCommand starts the cron.job command of a job that calls a plugin
// function: "plugin function <id>-<slug>". As SQL it is a syntax error, so a
// copy that some other role runs fails instead of doing something.
const functionCommand = "plugin function "

// CronCommand is the cron.job command of a job: its SQL, or the function call.
func CronCommand(id string, j CronJob) string {
	if j.Function != "" {
		return functionCommand + FunctionName(id, j.Function)
	}
	return j.SQL
}

// CronPrefix starts the name of every cron job of a plugin.
func CronPrefix(id string) string { return "plugin:" + id + ":" }

// TriggerName is the name of the n-th trigger (from 1) of a plugin.
func TriggerName(id string, n int) string {
	return "plugin_" + underscored(id) + "__" + strconv.Itoa(n)
}

// envID is the id as it appears in env names: upper case, "_".
func envID(id string) string { return strings.ToUpper(underscored(id)) }

// SecretEnv is the env name (and project_env key) of a plugin secret.
func SecretEnv(id, key string) string { return "PLUGIN_" + envID(id) + "_" + key }

// SecretPrefix starts the env name of every secret of a plugin.
func SecretPrefix(id string) string { return "PLUGIN_" + envID(id) + "_" }

// SettingEnv is the env name of a plugin setting.
func SettingEnv(id, key string) string {
	return "PLUGIN_" + envID(id) + "_SETTING_" + strings.ToUpper(key)
}
