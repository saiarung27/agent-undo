package dbguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/saiarung27/oops-guard/internal/redact"
)

// Dump records one database backup.
type Dump struct {
	ID      string    `json:"id"`
	Seq     int       `json:"seq"`
	Created time.Time `json:"created"`
	Engine  string    `json:"engine"`
	Target  string    `json:"target"` // masked URL or sqlite path
	Path    string    `json:"sqlite_path,omitempty"`
	File    string    `json:"file"`
	Size    int64     `json:"size"`
	Command string    `json:"command"`
	Reason  string    `json:"reason"`
}

// Timeout bounds a dump so an agent hook can't hang forever.
var Timeout = func() time.Duration {
	if v, err := strconv.Atoi(os.Getenv("OOPS_DB_TIMEOUT")); err == nil && v > 0 {
		return time.Duration(v) * time.Second
	}
	return 90 * time.Second
}()

// lookPath is replaceable in tests.
var lookPath = exec.LookPath

// TakeDump backs up t into dir (the project's db folder).
func TakeDump(dir string, t *Target, cmd, reason string) (*Dump, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	seq := 1
	if ds, _ := ListDumps(dir); len(ds) > 0 {
		seq = ds[len(ds)-1].Seq + 1
	}
	now := time.Now().UTC()
	d := &Dump{
		ID:      fmt.Sprintf("%s-%04d", now.Format("20060102T150405"), seq),
		Seq:     seq,
		Created: now,
		Engine:  t.Engine,
		Target:  t.Name(),
		Path:    t.Path,
		Command: redact.Command(cmd),
		Reason:  reason,
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	var err error
	switch t.Engine {
	case "postgres":
		d.File = filepath.Join(dir, d.ID+".pgdump")
		err = run(ctx, nil, "pg_dump", "--format=custom", "--file="+d.File, "--dbname="+t.URL)
	case "mysql":
		d.File = filepath.Join(dir, d.ID+".sql")
		args, env, e := mysqlArgs(t.URL)
		if e != nil {
			return nil, e
		}
		db := strings.TrimPrefix(mustURL(t.URL).Path, "/")
		args = append(args, "--single-transaction", "--routines", "--triggers", "--events", "--result-file="+d.File)
		tool := firstInstalled("mysqldump", "mariadb-dump")
		if knowsColumnStatistics(tool) {
			// MySQL 8's mysqldump reads a table MariaDB doesn't have.
			args = append(args, "--column-statistics=0")
		}
		args = append(args, "--databases", db)
		err = run(ctx, env, tool, args...)
	case "sqlite":
		d.File = filepath.Join(dir, d.ID+".sqlite")
		err = sqliteBackup(ctx, t.Path, d.File)
	case "mongo":
		d.File = filepath.Join(dir, d.ID+".archive.gz")
		err = run(ctx, nil, "mongodump", "--uri="+t.URL, "--archive="+d.File, "--gzip")
	default:
		err = fmt.Errorf("oops can't back up %s databases yet", t.Engine)
	}
	if err != nil {
		os.Remove(d.File)
		return nil, err
	}
	fi, err := os.Stat(d.File)
	if err != nil {
		return nil, fmt.Errorf("dump produced no file: %w", err)
	}
	if fi.Size() == 0 {
		os.Remove(d.File)
		return nil, errors.New("dump came out empty")
	}
	os.Chmod(d.File, 0o600)
	d.Size = fi.Size()
	b, _ := json.MarshalIndent(d, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, d.ID+".json"), b, 0o600); err != nil {
		return nil, err
	}
	return d, nil
}

// firstInstalled returns the first of names on PATH, or the first name
// (so the error message names the usual tool) when none is.
func firstInstalled(names ...string) string {
	for _, n := range names {
		if _, err := lookPath(n); err == nil {
			return n
		}
	}
	return names[0]
}

// knowsColumnStatistics reports whether this mysqldump has the MySQL 8
// --column-statistics option (MariaDB's doesn't, and rejects it).
func knowsColumnStatistics(tool string) bool {
	path, err := lookPath(tool)
	if err != nil {
		return false
	}
	out, _ := exec.Command(path, "--help").Output()
	return bytes.Contains(out, []byte("column-statistics"))
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		return &url.URL{}
	}
	return u
}

// mysqlArgs turns a mysql:// URL into client flags. The password goes in
// the environment (MYSQL_PWD), not on the command line where other users
// could see it in the process list.
func mysqlArgs(raw string) ([]string, []string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, nil, err
	}
	var args, env []string
	if h := u.Hostname(); h != "" {
		// Passed through as written: like the mysql client itself,
		// "localhost" means the local socket and 127.0.0.1 means TCP.
		args = append(args, "--host="+h)
	}
	if p := u.Port(); p != "" {
		args = append(args, "--port="+p)
	}
	if u.User != nil {
		args = append(args, "--user="+u.User.Username())
		if pw, ok := u.User.Password(); ok {
			env = append(env, "MYSQL_PWD="+pw)
		}
	}
	return args, env, nil
}

func run(ctx context.Context, env []string, name string, args ...string) error {
	path, err := lookPath(name)
	if err != nil {
		return fmt.Errorf("%s is not installed, so oops can't back up this database", name)
	}
	c := exec.CommandContext(ctx, path, args...)
	c.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	c.Stdin = nil
	if err := c.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s took longer than %s (set OOPS_DB_TIMEOUT)", name, Timeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return fmt.Errorf("%s failed: %s", name, firstNonEmpty(msg, err.Error()))
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// sqliteBackup uses sqlite3's online .backup when available (safe while
// another process writes), otherwise copies the file and its WAL.
func sqliteBackup(ctx context.Context, src, dst string) error {
	if !isSQLite(src) {
		if _, err := os.Stat(src); err != nil {
			return fmt.Errorf("sqlite database %s not found", src)
		}
		return fmt.Errorf("%s is not a SQLite database", src)
	}
	if _, err := lookPath("sqlite3"); err == nil {
		if err := run(ctx, nil, "sqlite3", src, ".backup '"+strings.ReplaceAll(dst, "'", "''")+"'"); err == nil {
			return nil
		}
	}
	if err := copyFile(src, dst); err != nil {
		return err
	}
	if _, err := os.Stat(src + "-wal"); err == nil {
		if err := copyFile(src+"-wal", dst+"-wal"); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// ListDumps returns the dumps in dir, oldest first.
func ListDumps(dir string) ([]Dump, error) {
	fs, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Dump
	for _, f := range fs {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			continue
		}
		var d Dump
		if json.Unmarshal(b, &d) == nil {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

// RestoreDump loads d back into its database. connURL supplies
// credentials for postgres/mysql (dumps never store passwords).
func RestoreDump(dir string, d Dump, connURL string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	switch d.Engine {
	case "postgres":
		if err := ensurePostgresDB(ctx, connURL); err != nil {
			return err
		}
		return pgRestore(ctx, connURL, d.File)
	case "mysql":
		args, env, err := mysqlArgs(connURL)
		if err != nil {
			return err
		}
		path, err := lookPath(firstInstalled("mysql", "mariadb"))
		if err != nil {
			return errors.New("mysql client is not installed")
		}
		in, err := os.Open(d.File)
		if err != nil {
			return err
		}
		defer in.Close()
		c := exec.CommandContext(ctx, path, args...)
		c.Env = append(os.Environ(), env...)
		c.Stdin = in
		var stderr bytes.Buffer
		c.Stderr = &stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("mysql failed: %s", firstNonEmpty(strings.TrimSpace(stderr.String()), err.Error()))
		}
		return nil
	case "sqlite":
		// Keep what's there now, then put the dump back atomically.
		if _, err := os.Stat(d.Path); err == nil {
			if _, err := TakeDump(dir, &Target{Engine: "sqlite", Path: d.Path}, "oops db restore", "state before restore"); err != nil {
				return fmt.Errorf("couldn't save the current database first: %w", err)
			}
		}
		tmp := d.Path + ".oops-restore"
		if err := copyFile(d.File, tmp); err != nil {
			return err
		}
		os.Remove(d.Path + "-wal")
		os.Remove(d.Path + "-shm")
		if _, err := os.Stat(d.File + "-wal"); err == nil {
			if err := copyFile(d.File+"-wal", d.Path+"-wal"); err != nil {
				return err
			}
		}
		return os.Rename(tmp, d.Path)
	case "mongo":
		return run(ctx, nil, "mongorestore", "--uri="+connURL, "--archive="+d.File, "--gzip", "--drop")
	}
	return fmt.Errorf("can't restore %s dumps", d.Engine)
}

// ensurePostgresDB creates the database if a DROP DATABASE removed it.
func ensurePostgresDB(ctx context.Context, connURL string) error {
	if run(ctx, nil, "psql", "--dbname="+connURL, "-tAc", "select 1") == nil {
		return nil
	}
	u, err := url.Parse(connURL)
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(u.Path, "/")
	if name == "" {
		return errors.New("no database name in the connection URL")
	}
	u.Path = "/postgres"
	ident := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	return run(ctx, nil, "psql", "--dbname="+u.String(), "-v", "ON_ERROR_STOP=1", "-c", "CREATE DATABASE "+ident)
}

// SameDatabase reports whether a live connection URL points at the same
// database as a masked one from a dump record.
func SameDatabase(masked, live string) bool {
	a, err1 := url.Parse(masked)
	b, err2 := url.Parse(live)
	if err1 != nil || err2 != nil {
		return false
	}
	return a.Hostname() == b.Hostname() && a.Port() == b.Port() && a.Path == b.Path &&
		a.User.Username() == b.User.Username()
}

// PruneDumps deletes backups beyond the newest keep, and those older than
// maxAge. The newest backup is always kept. It returns the bytes freed.
func PruneDumps(dir string, keep int, maxAge time.Duration) (int64, error) {
	ds, err := ListDumps(dir)
	if err != nil {
		return 0, err
	}
	var freed int64
	for i, d := range ds {
		fromEnd := len(ds) - i
		if fromEnd == 1 {
			break
		}
		if fromEnd > keep || (maxAge > 0 && time.Since(d.Created) > maxAge) {
			if d.File != "" && filepath.Dir(d.File) == filepath.Clean(dir) {
				os.Remove(d.File)
			}
			os.Remove(filepath.Join(dir, d.ID+".json"))
			freed += d.Size
		}
	}
	return freed, nil
}

// pgRestore runs pg_restore. A pg_restore newer than the server emits
// SET commands for settings the server doesn't have (for example
// transaction_timeout from version 17 against a 16 server); those
// errors are harmless and ignored. Any other error fails the restore.
func pgRestore(ctx context.Context, connURL, file string) error {
	path, err := lookPath("pg_restore")
	if err != nil {
		return errors.New("pg_restore is not installed")
	}
	c := exec.CommandContext(ctx, path, "--clean", "--if-exists", "--no-owner", "--dbname="+connURL, file)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	if err := c.Run(); err == nil {
		return nil
	} else if ctx.Err() != nil {
		return fmt.Errorf("pg_restore took longer than %s (set OOPS_DB_TIMEOUT)", Timeout)
	}
	if onlyHarmlessPgErrors(stderr.String()) {
		return nil
	}
	msg := strings.TrimSpace(stderr.String())
	if len(msg) > 600 {
		msg = msg[:600]
	}
	return fmt.Errorf("pg_restore failed: %s", msg)
}

func onlyHarmlessPgErrors(stderr string) bool {
	n := 0
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.Contains(line, "error:") {
			continue
		}
		if !strings.Contains(line, "unrecognized configuration parameter") {
			return false
		}
		n++
	}
	return n > 0
}
