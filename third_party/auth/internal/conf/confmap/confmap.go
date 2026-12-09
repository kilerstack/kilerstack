// Package confmap loads a GlobalConfiguration from a map of GOTRUE_* values.
//
// Added for kilerstack. The upstream loader (confload) reads the process
// environment, which allows one configuration per process. kilerstack runs one
// GoTrue API per project in one process, so each project loads its own map.
package confmap

import (
	"github.com/supabase/auth/internal/conf"
	"github.com/supabase/auth/internal/forks/envconfig"
)

// Load builds, defaults and validates a configuration from env. Keys use the
// same names as the container (GOTRUE_*, API_EXTERNAL_URL, DATABASE_URL).
// It does not touch the process environment.
func Load(env map[string]string) (*conf.GlobalConfiguration, error) {
	lookup := func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
	config := new(conf.GlobalConfiguration)
	if err := envconfig.ProcessWith(lookup, "gotrue", config); err != nil {
		return nil, err
	}
	if err := config.ApplyDefaults(); err != nil {
		return nil, err
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := config.PopulateGlobal(); err != nil {
		return nil, err
	}
	return config, nil
}
