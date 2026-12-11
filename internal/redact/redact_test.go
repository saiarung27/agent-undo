package redact

import (
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	cases := []struct{ in, secret string }{
		{`psql "postgres://app:S3cretPw@db:5432/shop" -c "DROP TABLE users"`, "S3cretPw"},
		{`mongosh mongodb+srv://u:Mng0Pw@c.example.net/db --eval "db.dropDatabase()"`, "Mng0Pw"},
		{`PGPASSWORD=hunter22 psql -h db -c "truncate t"`, "hunter22"},
		{`MYSQL_PWD='q w e' mysql -u root -e "drop database x"`, "q w e"},
		{`mysql -u root -pTopSecret1 shop -e "DELETE FROM t"`, "TopSecret1"},
		{`mongosh --host h -u admin --password Pw9xyz db`, "Pw9xyz"},
		{`mysqldump --password=Abc123x shop > x.sql`, "Abc123x"},
		{`curl -H "Authorization: Bearer abcdef123456" https://api.example.com`, "abcdef123456"},
		{`export OPENAI_API_KEY=sk-abcdefghijklmnopqrstuvwx && rm -rf build`, "sk-abcdefghijklmnopqrstuvwx"},
		{`git push https://x:ghp_abcdefghijklmnopqrstuvwxyz0123456789@github.com/o/r`, "ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
		{`$env:DB_PASSWORD="p@ss"; Remove-Item -Recurse src`, "p@ss"},
		{`AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG aws s3 rm s3://b --recursive`, "wJalrXUtnFEMI"},
	}
	for _, c := range cases {
		got := Command(c.in)
		if strings.Contains(got, c.secret) {
			t.Errorf("Command(%q) = %q still has %q", c.in, got, c.secret)
		}
	}
	for _, keep := range []string{
		"rm -rf build && git reset --hard HEAD~1",
		`psql "postgres://app@db/shop" -c "DROP TABLE users"`,
		`mysql -u root -p shop -e "DROP TABLE t"`,
		`PGPASSWORD=$DB_PW psql -c "drop table t"`,
		"find . -name '*.tmp' -delete",
	} {
		if got := Command(keep); got != keep {
			t.Errorf("Command(%q) changed it to %q", keep, got)
		}
	}
}

func FuzzCommand(f *testing.F) {
	f.Add("psql postgres://u:pw@h/db")
	f.Fuzz(func(t *testing.T, s string) {
		Command(s)
		if Command(Command(s)) != Command(s) {
			t.Fatalf("not stable: %q", s)
		}
	})
}
