// Package redact hides passwords and tokens in shell commands before
// oops saves them. Snapshots and database backups record the command
// that triggered them (shown by `oops list`), and agents often put
// credentials right in the command line.
package redact

import (
	"regexp"
	"strings"
)

const mask = "xxxxx"

var (
	// scheme://user:secret@host
	urlCreds = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s:/@'"]*:)[^\s'"]+@`)
	// NAME=value where NAME looks like a secret (PGPASSWORD, API_KEY, GITHUB_TOKEN, $env:X=...).
	secretAssign = regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:PASS|PWD|SECRET|TOKEN|API_?KEY|ACCESS_?KEY|PRIVATE_?KEY|CREDENTIAL)[A-Z0-9_]*\s*=\s*)("[^"]*"|'[^']*'|[^\s;&|]+)`)
	// --password=x, --password x, --token x, --api-key x and the like.
	secretFlag = regexp.MustCompile(`(?i)(--?(?:password|passwd|pass|token|api-?key|secret|auth-?token)(?:=|\s+))("[^"]*"|'[^']*'|[^\s;&|]+)`)
	// mysql -pSECRET (attached form only; "-p" alone prompts).
	mysqlP = regexp.MustCompile(`(\b(?:mysql|mysqldump|mariadb|mariadb-dump|mysqladmin)\b[^;&|]*?\s-p)([^\s;&|]+)`)
	// Authorization: Bearer xyz, -H "Authorization: token xyz"
	bearer = regexp.MustCompile(`(?i)(authorization:\s*(?:bearer|token|basic)\s+)([^\s'"]+)`)
	// Well-known token shapes anywhere in the line.
	tokens = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{20,}|sk-[A-Za-z0-9_-]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{35})\b`)
)

// Command returns cmd with credentials replaced by xxxxx.
func Command(cmd string) string {
	if cmd == "" {
		return cmd
	}
	cmd = urlCreds.ReplaceAllString(cmd, "${1}"+mask+"@")
	cmd = secretAssign.ReplaceAllStringFunc(cmd, func(m string) string {
		sub := secretAssign.FindStringSubmatch(m)
		return sub[1] + quoteLike(sub[2])
	})
	cmd = secretFlag.ReplaceAllStringFunc(cmd, func(m string) string {
		sub := secretFlag.FindStringSubmatch(m)
		return sub[1] + quoteLike(sub[2])
	})
	cmd = mysqlP.ReplaceAllString(cmd, "${1}"+mask)
	cmd = bearer.ReplaceAllString(cmd, "${1}"+mask)
	cmd = tokens.ReplaceAllString(cmd, mask)
	return cmd
}

func quoteLike(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return string(v[0]) + mask + string(v[0])
	}
	if strings.HasPrefix(v, "$") {
		return v // a variable reference, not the secret itself
	}
	return mask
}
