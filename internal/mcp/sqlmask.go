package mcp

import (
	"regexp"
	"strings"
)

// SQL results come back as columns plus rows of plain strings, so the JSON
// field patterns of Masker never see a column name next to its value. This
// file masks the cells of run_sql results:
//
//   - every cell of a column whose name says password, secret or token
//     (auth.users.encrypted_password, auth.refresh_tokens.token,
//     auth.mfa_factors.secret, vault.decrypted_secrets.decrypted_secret, ...);
//   - inside any cell, a bcrypt hash and JSON fields that name a secret
//     (select row_to_json(u) from auth.users u).
//
// An alias that hides the name (select encrypted_password as x) is caught
// only by the bcrypt pattern. --allow-secrets turns this off.

var (
	// A column name that holds a secret.
	secretColRe = regexp.MustCompile(`(?i)(password|passwd|(^|_)pass(_|$)|secret|token|private_key|api_?key|access_key|credential|otp_code|recovery_code)`)
	// Names that hold one of the words above but carry no secret: times, ids, kinds, counts, flags.
	plainColRe = regexp.MustCompile(`(?i)(_at|_id|_type|_count|_length|_enabled|_expires_in|_expiry|_name)$`)
	bcryptRe   = regexp.MustCompile(`\$2[abxy]?\$\d\d\$[./A-Za-z0-9]{53}`)
)

// secretColumn reports whether a result column name holds a secret.
func secretColumn(name string) bool {
	return secretColRe.MatchString(name) && !plainColRe.MatchString(name)
}

// maskCell masks secrets inside one cell value.
func maskCell(v string) string {
	v = bcryptRe.ReplaceAllString(v, maskText)
	if strings.Contains(v, `"`) {
		v = jsonSecretRe.ReplaceAllString(v, `${1}${2}"`+maskText+`"`)
	}
	return v
}

// maskSQLResult masks the cells of an sql/exec answer in place.
func maskSQLResult(out map[string]any) {
	stmts, _ := out["statements"].([]any)
	for _, st := range stmts {
		m, _ := st.(map[string]any)
		if m == nil {
			continue
		}
		cols, _ := m["columns"].([]any)
		secret := make([]bool, len(cols))
		for i, c := range cols {
			cm, _ := c.(map[string]any)
			name, _ := cm["name"].(string)
			secret[i] = secretColumn(name)
		}
		rows, _ := m["rows"].([]any)
		for _, r := range rows {
			cells, _ := r.([]any)
			for i, cell := range cells {
				s, ok := cell.(string)
				if !ok {
					continue // NULL stays null
				}
				if i < len(secret) && secret[i] {
					cells[i] = maskText
				} else {
					cells[i] = maskCell(s)
				}
			}
		}
	}
}
