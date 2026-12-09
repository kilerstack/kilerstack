// Package realtime runs one shared Supabase Realtime container in multi-tenant
// mode. Every kilerstack project is one tenant: it has its own database (p_<ref>)
// and its own JWT secret. The package
//
//   - starts the container and its meta DB (kilerstack_realtime) on demand,
//   - registers a project as a tenant when the project starts and removes it
//     (with its replication slot) when the project stops or is deleted,
//   - serves /realtime/v1/* in the gateway and forwards WebSocket and
//     broadcast requests to the container with the tenant in the Host header.
//
// Everything plugs in from init(); see register.go.
package realtime

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/names"
)

// Image is the pinned Realtime image. Change it only together with an e2e run.
const Image = "public.ecr.aws/supabase/realtime:v2.181.0"

var (
	// MetaDB is Realtime's own database in the kilerstack cluster. It holds the
	// tenant list. It is separate from the kilerstack meta DB and from projects.
	MetaDB = names.Current().RealtimeMetaDB

	// tenantHostSuffix is the Host the gateway sends: <ref>.<suffix>. Realtime
	// takes the first label as the tenant's external id.
	tenantHostSuffix = names.Current().RealtimeTenantSuffix
)

const (

	// portOffset: the container publishes 127.0.0.1:<PortStart+portOffset>.
	// Core uses +0 (gateway) and +1 (Postgres), projects start at +10.
	portOffset = 4

	// containerPort is the HTTP port inside the container.
	containerPort = 4000
)

// containerName is ks-<instance>-realtime.
func containerName(cfg *config.Config) string { return cfg.Name("realtime") }

// hostPort is the loopback port of the container.
func hostPort(cfg *config.Config) int { return cfg.PortStart + portOffset }

// apiURL is how kilerstack (on the host) reaches the Realtime HTTP API.
func apiURL(cfg *config.Config) string { return fmt.Sprintf("http://127.0.0.1:%d", hostPort(cfg)) }

// tenantHost is the Host header value for a project.
func tenantHost(ref string) string { return ref + "." + tenantHostSuffix }

// slotName is the logical replication slot of a tenant. Slot names are
// cluster-wide, and every tenant lives in the same cluster, so each tenant
// needs its own name. Postgres limits it to 63 chars; a ref has at most 30.
func slotName(ref string) string { return "gb_rt_" + ref }

// derive makes a stable secret from the cluster password. No extra file is
// needed, and the value survives restarts. Changing KILERSTACK_DB_PASSWORD
// changes it: kilerstack re-registers every tenant at start, so that is fine.
func derive(cfg *config.Config, label string) string {
	mac := hmac.New(sha256.New, []byte(cfg.DBPassword))
	mac.Write([]byte(names.Current().RealtimeSecretLabel + label))
	return hex.EncodeToString(mac.Sum(nil))
}

// encKey is the AES key Realtime uses for tenant settings. It must be 16 bytes.
func encKey(cfg *config.Config) string { return derive(cfg, "db_enc_key")[:16] }

// apiSecret signs the tokens kilerstack sends to the Realtime tenant API.
func apiSecret(cfg *config.Config) string { return derive(cfg, "api_jwt_secret") }
