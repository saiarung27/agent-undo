package dbguard

import (
	"regexp"
	"strings"
	"testing"
)

func FuzzDetectAndResolve(f *testing.F) {
	for _, s := range []string{
		`psql "postgres://u:pw@h/db" -c "DROP TABLE x"`, `mysql -u root -p -e "DROP DATABASE shop"`,
		`mongosh --host h --port 1 db --eval "db.dropDatabase()"`, `sqlite3 app.db "delete from t"`,
		`redis-cli FLUSHALL`, `DATABASE_URL=postgres://a@b/c npx prisma migrate reset --force`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, cmd string) {
		Detect(cmd)
		Resolve(cmd, t.TempDir(), t.TempDir(), "", nil)
	})
}

// A masked URL must never contain the password, whatever its shape.
func FuzzMaskURL(f *testing.F) {
	f.Add("postgres", "user", "host:5432", "/db?sslmode=require")
	f.Add("mysql", "r%40t", "[::1]:3306", "/")
	f.Add("mongodb+srv", "a", "c.example.net", "/x?authSource=admin")
	f.Fuzz(func(t *testing.T, scheme, user, host, rest string) {
		const pw = "Zq7SecretPw9"
		// Only real schemes: MaskURL is applied to database URLs.
		if scheme == "" || !regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`).MatchString(scheme) {
			return
		}
		// A raw / ? or @ in the user name or host ends the userinfo by
		// URL grammar, so the string is no longer user:password@host.
		if strings.ContainsAny(user+host, "/?@\\ \t\r\n") {
			return
		}
		raw := scheme + "://" + user + ":" + pw + "@" + host + rest
		if strings.Contains(MaskURL(raw), pw) {
			t.Fatalf("MaskURL(%q) = %q leaks the password", raw, MaskURL(raw))
		}
	})
}
