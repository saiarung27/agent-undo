package dbguard

// Round trips against real database servers. Each test is skipped unless
// its environment variable is set (CI sets them; see .github/workflows):
//
//	OOPS_MYSQL_TEST_URL    mysql://root:pw@127.0.0.1:3306/
//	OOPS_MARIADB_TEST_URL  mysql://root:pw@127.0.0.1:3307/
//	OOPS_MONGO_TEST_URL    mongodb://127.0.0.1:27017/
//
// Every test builds a database, records a fingerprint of it, lets oops back
// it up the way the hook would (Detect, Resolve, TakeDump), runs the real
// destructive command, restores, and compares fingerprints.

import (
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
)

type mysqlServer struct {
	t     *testing.T
	admin *url.URL // no database in the path
	pw    string
}

func newMySQL(t *testing.T, env string) *mysqlServer {
	raw := os.Getenv(env)
	if raw == "" {
		t.Skip("set " + env + " to run")
	}
	for _, tools := range [][]string{{"mysql", "mariadb"}, {"mysqldump", "mariadb-dump"}} {
		if _, err := exec.LookPath(firstInstalled(tools...)); err != nil {
			t.Skip(tools[0] + " not installed")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/"
	pw, _ := u.User.Password()
	return &mysqlServer{t: t, admin: u, pw: pw}
}

func (s *mysqlServer) flags() []string {
	return []string{"-h", s.admin.Hostname(), "-P", s.admin.Port(), "-u", s.admin.User.Username()}
}

func (s *mysqlServer) exec(db, sql string) string {
	s.t.Helper()
	args := append(s.flags(), "-N", "-B")
	if db != "" {
		args = append(args, db)
	}
	args = append(args, "-e", sql)
	c := exec.Command(firstInstalled("mysql", "mariadb"), args...)
	c.Env = append(os.Environ(), "MYSQL_PWD="+s.pw)
	out, err := c.CombinedOutput()
	if err != nil {
		s.t.Fatalf("mysql %q: %v\n%s", sql, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (s *mysqlServer) url(db string) string {
	u := *s.admin
	u.Path = "/" + db
	return u.String()
}

// fingerprint covers rows (with unicode and binary data), a view, a
// trigger and auto-increment state.
func (s *mysqlServer) fingerprint(db string) string {
	return strings.Join([]string{
		s.exec(db, "SELECT GROUP_CONCAT(CONCAT(id,':',name,':',HEX(avatar)) ORDER BY id SEPARATOR '|') FROM users"),
		s.exec(db, "SELECT GROUP_CONCAT(total ORDER BY id) FROM orders"),
		s.exec(db, "SELECT COUNT(*) FROM big"),
		s.exec(db, "SELECT GROUP_CONCAT(name ORDER BY id) FROM user_names"),
		s.exec(db, "SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE()"),
	}, "\n")
}

func (s *mysqlServer) build(db string) {
	s.exec("", "DROP DATABASE IF EXISTS "+db)
	s.exec("", "CREATE DATABASE "+db+" CHARACTER SET utf8mb4")
	s.exec(db, `CREATE TABLE users(id INT PRIMARY KEY AUTO_INCREMENT, name VARCHAR(100), avatar BLOB) ENGINE=InnoDB;
INSERT INTO users(name, avatar) VALUES ('ada', X'00FF10'), ('grâce 🎉', NULL), ('o''brien', X'DEADBEEF');
CREATE TABLE orders(id INT PRIMARY KEY AUTO_INCREMENT, user_id INT, total DECIMAL(10,2), FOREIGN KEY (user_id) REFERENCES users(id)) ENGINE=InnoDB;
INSERT INTO orders(user_id, total) VALUES (1, 9.99), (2, 120.50), (3, 0.01);
CREATE TABLE big(id INT PRIMARY KEY AUTO_INCREMENT, pad VARCHAR(200));
INSERT INTO big(pad) SELECT REPEAT('x', 200) FROM information_schema.COLUMNS a CROSS JOIN information_schema.COLUMNS b LIMIT 20000;
CREATE VIEW user_names AS SELECT id, name FROM users;
CREATE TRIGGER orders_nonneg BEFORE INSERT ON orders FOR EACH ROW SET NEW.total = GREATEST(NEW.total, 0);`)
}

// guard backs the database up the way the hook does for cmd.
func guardDump(t *testing.T, cmd, wantEngine string, env []string) (*Dump, string) {
	t.Helper()
	risk := Detect(cmd)
	if risk == nil || risk.Engine != wantEngine {
		t.Fatalf("Detect(%q) = %+v, want engine %s", cmd, risk, wantEngine)
	}
	tg, err := Resolve(cmd, t.TempDir(), t.TempDir(), risk.Engine, env)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", cmd, err)
	}
	dir := t.TempDir()
	d, err := TakeDump(dir, tg, cmd, risk.Reason)
	if err != nil {
		t.Fatalf("TakeDump: %v", err)
	}
	if strings.Contains(string(mustRead(t, d.File)), "MYSQL_PWD") {
		t.Fatal("dump mentions the password variable")
	}
	return d, dir
}

func mustRead(t *testing.T, p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func runShell(t *testing.T, env []string, name string, args ...string) {
	t.Helper()
	c := exec.Command(name, args...)
	c.Env = append(os.Environ(), env...)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

func testMySQLFamily(t *testing.T, env string) {
	s := newMySQL(t, env)
	const db = "oops_live"
	pwEnv := []string{"MYSQL_PWD=" + s.pw}
	cases := []struct {
		name, sql string
		viaURL    bool
	}{
		{"drop database", "DROP DATABASE " + db, false},
		{"truncate", "TRUNCATE TABLE big", false},
		{"delete without where", "DELETE FROM orders", true},
		{"drop table", "SET FOREIGN_KEY_CHECKS=0; DROP TABLE users", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s.build(db)
			want := s.fingerprint(db)
			args := append(s.flags(), db, "-e", tc.sql)
			cmd := "mysql " + strings.Join(quoteAll(args), " ")
			if tc.viaURL {
				// The same command with only DATABASE_URL to go on.
				cmd = `mysql -h 127.0.0.1 -e "` + tc.sql + `"`
			}
			env := pwEnv
			if tc.viaURL {
				env = append(env[:len(env):len(env)], "DATABASE_URL="+s.url(db))
			}
			d, dir := guardDump(t, cmd, "mysql", env)
			runShell(t, pwEnv, firstInstalled("mysql", "mariadb"), args...)
			if tc.name == "drop database" {
				s.exec("", "SELECT 1") // server still fine
			}
			if err := RestoreDump(dir, *d, s.url(db)); err != nil {
				t.Fatalf("restore: %v", err)
			}
			if got := s.fingerprint(db); got != want {
				t.Fatalf("after restore:\n%s\nwant:\n%s", got, want)
			}
		})
	}
	s.exec("", "DROP DATABASE IF EXISTS "+db)
}

func quoteAll(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return out
}

func TestMySQLRoundTrip(t *testing.T)   { testMySQLFamily(t, "OOPS_MYSQL_TEST_URL") }
func TestMariaDBRoundTrip(t *testing.T) { testMySQLFamily(t, "OOPS_MARIADB_TEST_URL") }

func TestMongoRoundTrip(t *testing.T) {
	raw := os.Getenv("OOPS_MONGO_TEST_URL")
	if raw == "" {
		t.Skip("set OOPS_MONGO_TEST_URL to run")
	}
	for _, tool := range []string{"mongosh", "mongodump", "mongorestore"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not installed")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/oops_live"
	dbURL := u.String()
	sh := func(js string) string {
		t.Helper()
		out, err := exec.Command("mongosh", dbURL, "--quiet", "--eval", js).CombinedOutput()
		if err != nil {
			t.Fatalf("mongosh %q: %v\n%s", js, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	build := func() {
		sh(`db.dropDatabase();
db.users.insertMany([{_id: 1, name: "ada", tags: ["a","b"], at: new Date(0), bin: BinData(0, "AP8Q")}, {_id: 2, name: "grâce 🎉", n: NumberLong("9007199254740993")}]);
db.users.createIndex({name: 1}, {unique: true});
db.logs.insertMany(Array.from({length: 5000}, (_, i) => ({i, msg: "x".repeat(100)})));`)
	}
	fp := func() string {
		return sh(`JSON.stringify([db.users.find().sort({_id:1}).toArray(), db.logs.countDocuments(), db.users.getIndexes().map(i => i.name).sort()])`)
	}
	cases := []struct{ name, js string }{
		{"drop database", "db.dropDatabase()"},
		{"drop collection", "db.users.drop()"},
		{"delete everything", "db.logs.deleteMany({})"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build()
			want := fp()
			cmd := `mongosh ` + dbURL + ` --eval "` + tc.js + `"`
			if tc.name == "drop collection" {
				// Flags instead of a URL, as people usually type it.
				cmd = `mongosh --host ` + u.Hostname() + ` --port ` + u.Port() + ` oops_live --eval "` + tc.js + `"`
			}
			d, dir := guardDump(t, cmd, "mongo", nil)
			sh(tc.js)
			if err := RestoreDump(dir, *d, dbURL); err != nil {
				t.Fatalf("restore: %v", err)
			}
			if got := fp(); got != want {
				t.Fatalf("after restore:\n%s\nwant:\n%s", got, want)
			}
		})
	}
	sh("db.dropDatabase()")
}
