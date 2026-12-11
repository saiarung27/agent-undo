// Package dbguard spots shell commands that can destroy database data,
// works out which database they touch, and takes a dump first.
package dbguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Risk describes a command that can destroy database data.
type Risk struct {
	Reason string // what matched, for messages
	Engine string // "postgres", "mysql", "sqlite", "redis", "mongo" or "" when unknown
}

type rule struct {
	re     *regexp.Regexp
	reason string
	engine string
}

func r(expr, reason, engine string) rule {
	return rule{regexp.MustCompile(`(?is)` + expr), reason, engine}
}

// SQL statements that destroy data, wherever they appear in the command
// (psql -c, mysql -e, sqlite3 "...", python -c "...", ORM CLIs...).
var sqlRules = []rule{
	r(`\bdrop\s+(database|schema|table|view|materialized\s+view|owned|index|sequence|type|function|extension)\b`, "DROP statement", ""),
	r(`\btruncate\s+(table\s+)?[\w."\x60\[]`, "TRUNCATE statement", ""),
	r(`\bdelete\s+from\s+[\w."\x60\[\]]+\s*(;|"|'|\)|$)`, "DELETE without WHERE", ""),
	r(`\balter\s+table\b[^;]*\bdrop\b`, "ALTER TABLE ... DROP", ""),
	r(`\bdropDatabase\s*\(|\.drop\s*\(\s*\)|\bdeleteMany\s*\(\s*\{\s*\}\s*\)`, "MongoDB drop", "mongo"),
	r(`\bflushall\b|\bflushdb\b`, "Redis FLUSHALL/FLUSHDB", "redis"),
}

// Tools and framework commands that drop, reset or wipe a database.
var toolRules = []rule{
	r(`\bdropdb\b`, "dropdb", "postgres"),
	r(`\bmysqladmin\b.*\bdrop\b`, "mysqladmin drop", "mysql"),
	r(`\bprisma\s+migrate\s+reset\b`, "prisma migrate reset", ""),
	r(`\bprisma\s+db\s+push\b.*--(force-reset|accept-data-loss)`, "prisma db push --force-reset/--accept-data-loss", ""),
	r(`\b(rails|rake|bin/rails)\s+[^;&|]*\bdb:(drop|reset|schema:load|structure:load|migrate:reset|setup|truncate_all|purge|seed:replant)\b`, "Rails db task", ""),
	r(`\bmanage\.py\s+(flush|reset_db|sqlflush|reset_schema)\b`, "Django flush/reset", ""),
	r(`\bmanage\.py\s+migrate\s+\S+\s+zero\b`, "Django migrate to zero", ""),
	r(`\bartisan\s+(migrate:(fresh|reset|refresh|rollback)|db:wipe)\b`, "Laravel artisan reset", ""),
	r(`\bsupabase\s+db\s+reset\b`, "supabase db reset", "postgres"),
	r(`\bdrizzle-kit\s+(drop|push\b.*--force)`, "drizzle-kit drop/push --force", ""),
	r(`\btypeorm\b.*\bschema:(drop|sync)\b`, "typeorm schema:drop/sync", ""),
	r(`\bsequelize\b.*\bdb:(drop|migrate:undo:all)\b`, "sequelize drop/undo all", ""),
	r(`\bknex\s+migrate:(rollback\b.*--all|down)\b`, "knex rollback", ""),
	r(`\balembic\s+downgrade\b`, "alembic downgrade", ""),
	r(`\bflyway\b.*\bclean\b`, "flyway clean", ""),
	r(`\bliquibase\b.*\b(drop-all|dropAll|rollback)\b`, "liquibase drop-all/rollback", ""),
	r(`\bdiesel\s+(database\s+reset|migration\s+redo)\b`, "diesel reset", ""),
	r(`\bsqlx\s+database\s+(drop|reset)\b`, "sqlx database drop/reset", ""),
	r(`\bdbmate\s+(drop|rollback|down)\b`, "dbmate drop/rollback", ""),
	r(`\bgoose\b.*\b(reset|down-to|down)\b`, "goose down/reset", ""),
	r(`\bmigrate\b.*\b(drop|down)\b.*(-database|-path)|\bmigrate\b.*(-database|-path).*\b(drop|down)\b`, "golang-migrate drop/down", ""),
	r(`\bdocker(-compose|\s+compose)\b.*\bdown\b.*(\s-v\b|--volumes)`, "docker compose down -v (deletes database volumes)", ""),
	r(`\bdocker\s+volume\s+(rm|prune)\b`, "docker volume rm/prune", ""),
	r(`\bredis-cli\b.*\bflush(all|db)\b`, "redis-cli FLUSH", "redis"),
}

// dbCapable matches commands that can run SQL or database commands.
// SQL keywords elsewhere (a commit message saying "drop table") are not
// a database operation.
var dbCapable = regexp.MustCompile(`(?i)\b(psql|mysql|mariadb|sqlite3?|duckdb|mongosh|mongo|redis-cli|sqlcmd|clickhouse(-client)?|cockroach|cqlsh|turso|wrangler\s+d1|supabase|prisma\s+db\s+execute|dbshell|dbconsole|rails\s+(runner|r)\b|knex|sequelize|typeorm)\b|\b(python3?|node|bun|deno|ruby|php|perl)\s+(-c|-e|--eval|-r)\b`)

var updateRe = regexp.MustCompile(`(?is)\bupdate\s+[\w."\x60\[\]]+\s+set\s`)
var whereRe = regexp.MustCompile(`(?i)\bwhere\b`)

// Detect reports whether cmd may destroy database data.
func Detect(cmd string) *Risk {
	for _, ru := range toolRules {
		if ru.re.MatchString(cmd) {
			return &Risk{Reason: ru.reason, Engine: engineFromCommand(cmd, ru.engine)}
		}
	}
	if dbCapable.MatchString(cmd) {
		if rk := detectSQL(cmd); rk != nil {
			rk.Engine = engineFromCommand(cmd, rk.Engine)
			return rk
		}
	}
	// psql -f file.sql / mysql < file.sql / sqlite3 db < file.sql: look inside
	// the script if it's a local file.
	for _, f := range scriptFiles(cmd) {
		b, err := os.ReadFile(f)
		if err != nil || len(b) > 4<<20 {
			continue
		}
		if rk := detectSQL(string(b)); rk != nil {
			rk.Reason += " in " + filepath.Base(f)
			rk.Engine = engineFromCommand(cmd, rk.Engine)
			return rk
		}
	}
	return nil
}

func detectSQL(text string) *Risk {
	for _, ru := range sqlRules {
		if ru.re.MatchString(text) {
			return &Risk{Reason: ru.reason, Engine: ru.engine}
		}
	}
	// UPDATE ... SET with no WHERE before the statement ends.
	for _, loc := range updateRe.FindAllStringIndex(text, -1) {
		rest := text[loc[1]:]
		if i := strings.IndexAny(rest, ";"); i >= 0 {
			rest = rest[:i]
		}
		if !whereRe.MatchString(rest) {
			return &Risk{Reason: "UPDATE without WHERE"}
		}
	}
	return nil
}

var scriptRe = regexp.MustCompile(`(?:\s-f\s+|\s--file[=\s]+|<\s*|\.read\s+)("[^"]+"|'[^']+'|\S+\.sql)`)

func scriptFiles(cmd string) []string {
	var out []string
	for _, m := range scriptRe.FindAllStringSubmatch(cmd, -1) {
		out = append(out, strings.Trim(m[1], `"'`))
	}
	return out
}

func engineFromCommand(cmd, def string) string {
	l := strings.ToLower(cmd)
	switch {
	case strings.Contains(l, "postgres://") || strings.Contains(l, "postgresql://") ||
		regexp.MustCompile(`\b(psql|pg_restore|dropdb|supabase)\b`).MatchString(l):
		return "postgres"
	case strings.Contains(l, "mysql://") || regexp.MustCompile(`\b(mysql|mariadb|mysqladmin)\b`).MatchString(l):
		return "mysql"
	case regexp.MustCompile(`\bsqlite3?\b`).MatchString(l):
		return "sqlite"
	case regexp.MustCompile(`\bredis-cli\b`).MatchString(l):
		return "redis"
	case regexp.MustCompile(`\bmongo(sh)?\b`).MatchString(l):
		return "mongo"
	}
	return def
}
