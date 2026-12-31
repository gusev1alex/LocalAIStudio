package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func sqliteCacheFixtureManifest(t *testing.T) (string, string) {
	t.Helper()
	mod, e := os.ReadFile("go.mod")
	if e != nil {
		t.Fatal(e)
	}
	sum, e := os.ReadFile("go.sum")
	if e != nil {
		t.Fatal(e)
	}
	return strings.Replace(string(mod), "module localai.studio", "module example.com/fixture", 1), string(sum)
}

func TestPinnedGoManifestAndApproval(t *testing.T) {
	mod, sum := sqliteCacheFixtureManifest(t)
	plan, e := parseProjectCacheManifest(mod, sum)
	if e != nil || len(plan.Pins) < 10 || len(plan.Fingerprint) != 64 {
		t.Fatal(plan, e)
	}
	for _, bad := range []string{mod + "\nreplace modernc.org/sqlite => /tmp/private\n", mod + "\nrequire github.com/private-org/repo v1.0.0\n", mod + "\ntoolchain go1.99.0\n"} {
		if _, e = parseProjectCacheManifest(bad, sum); e == nil {
			t.Fatal("manifest accepted", bad)
		}
	}
	badSum := strings.Replace(sum, "h1:", "h1:AA", 1)
	if _, e = parseProjectCacheManifest(mod, badSum); e == nil {
		t.Fatal("bad checksum allowed")
	}
	for _, suffix := range []string{"\ngithub.com/private-org/repo v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n", "\nmodernc.org/sqlite v1.39.1 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"} {
		if _, e = parseProjectCacheManifest(mod, sum+suffix); e == nil {
			t.Fatal("foreign/duplicate pin accepted")
		}
	}
	r, _ := testProject(t)
	putProjectFile(t, r, "go.mod", mod)
	putProjectFile(t, r, "go.sum", sum)
	q := json.RawMessage(`{"program":"go","args":["test","./..."],"offline_dependencies":true}`)
	fingerprint, e := projectCheckApprovalFingerprint(r, q)
	if e != nil || fingerprint != plan.Fingerprint {
		t.Fatal(e, fingerprint)
	}
	if _, _, e = runProjectCheck(context.Background(), r, q); e == nil {
		t.Fatal("cached import without approval fingerprint")
	}
	putProjectFile(t, r, "go.sum", sum+"\n")
	if _, _, e = runProjectCheckApproved(context.Background(), r, q, fingerprint); e == nil || !strings.Contains(e.Error(), "не соответствует") {
		t.Fatal("changed manifest accepted", e)
	}
	q2 := json.RawMessage(`{"program":"go","args":["test","./..."]}`)
	plain, e := projectCheckApprovalFingerprint(r, q2)
	if e != nil || plain != "" {
		t.Fatal(e, plain)
	}
}

func TestHashZipPolicyAndH1(t *testing.T) {
	p := cachedModulePin{Path: "modernc.org/sqlite", Version: "v1.39.1"}
	prefix := p.Path + "@" + p.Version + "/"
	names := []string{prefix + "b.go", prefix + "a.go"}
	src := map[string]string{names[0]: "package a", names[1]: "package b"}
	makeZip := func(files map[string]string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for k, v := range files {
			w, e := z.Create(k)
			if e != nil {
				t.Fatal(e)
			}
			w.Write([]byte(v))
		}
		if e := z.Close(); e != nil {
			t.Fatal(e)
		}
		return b.Bytes()
	}
	h := sha256.New()
	sort.Strings(names)
	for _, n := range names {
		d := sha256.Sum256([]byte(src[n]))
		fmt.Fprintf(h, "%x  %s\n", d, n)
	}
	want := "h1:" + base64.StdEncoding.EncodeToString(h.Sum(nil))
	got, _, e := h1ModuleZip(context.Background(), makeZip(src), p)
	if e != nil || got != want {
		t.Fatal(got, want, e)
	}
	for _, name := range []string{"../outside", prefix + "../escape", prefix + "x\\escape", prefix + "../../etc/passwd", prefix + "x\ny"} {
		if _, _, e = h1ModuleZip(context.Background(), makeZip(map[string]string{name: "x"}), p); e == nil {
			t.Fatal("malformed archive accepted", name)
		}
	}
	if _, _, e = h1ModuleZip(context.Background(), makeZip(map[string]string{prefix + "a": "x", prefix + "A": "y"}), p); e == nil {
		t.Fatal("case collision allowed")
	}
}

func TestPinnedCacheRealSQLiteIfRequested(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("STUDIO_TEST_CACHED_SQLITE") != "1" {
		t.Skip("explicit local cache smoke only")
	}
	r, dir := testProject(t)
	mod, sum := sqliteCacheFixtureManifest(t)
	putProjectFile(t, r, "go.mod", mod)
	putProjectFile(t, r, "go.sum", sum)
	putProjectFile(t, r, "main.go", `package main
import("database/sql";_ "modernc.org/sqlite")
func main(){db,_:=sql.Open("sqlite",":memory:");if db!=nil{db.Close()}}
`)
	home, _ := os.UserHomeDir()
	hostCache := filepath.Join(home, "go", "pkg", "mod", "cache", "download", "modernc.org", "sqlite", "@v", "v1.39.1.mod")
	testSource := `package main
import("testing";"database/sql";"path/filepath";"os";"net")
func TestSQLiteCache(t *testing.T){p:=filepath.Join(t.TempDir(),"db.sqlite");db,e:=sql.Open("sqlite",p);if e!=nil{t.Fatal(e)};if _,e=db.Exec("CREATE TABLE fixture (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO fixture(name) VALUES ('cached')");e!=nil{t.Fatal(e)};db.Close();db,e=sql.Open("sqlite",p);if e!=nil{t.Fatal(e)};defer db.Close();var v string;if e=db.QueryRow("SELECT name FROM fixture WHERE id=1").Scan(&v);e!=nil||v!="cached"{t.Fatal(v,e)};if _,e=os.ReadFile(HOST_CACHE_PATH);e==nil{t.Fatal("host cache readable")};if _,e=os.ReadFile("/etc/hosts");e==nil{t.Fatal("unrelated /etc file readable")};if _,e=os.ReadFile("/etc/protocols");e!=nil{t.Fatal(e)};if c,e:=net.Listen("tcp","127.0.0.1:0");e==nil{c.Close();t.Fatal("network bind allowed")}}
`
	putProjectFile(t, r, "main_test.go", strings.ReplaceAll(testSource, "HOST_CACHE_PATH", fmt.Sprintf("%q", hostCache)))
	test := json.RawMessage(`{"program":"go","args":["test","./..."],"offline_dependencies":true}`)
	fp, e := projectCheckApprovalFingerprint(r, test)
	if e != nil {
		t.Fatal(e)
	}
	out, code, e := runProjectCheckApproved(context.Background(), r, test, fp)
	if e != nil || code != 0 {
		t.Fatalf("cached sqlite test %d %v %s", code, e, out)
	}
	t.Log(out)
	build := json.RawMessage(`{"program":"go","args":["build","."],"offline_dependencies":true,"output":"bin/sqlite-fixture"}`)
	fp, e = projectCheckApprovalFingerprint(r, build)
	if e != nil {
		t.Fatal(e)
	}
	out, code, e = runProjectCheckApproved(context.Background(), r, build, fp)
	if e != nil || code != 0 {
		t.Fatalf("cached sqlite build %d %v %s", code, e, out)
	}
	t.Log(out)
	if st, e := os.Stat(filepath.Join(dir, "bin/sqlite-fixture")); e != nil || st.Size() < 1000000 {
		t.Fatal("missing artifact", e)
	}
}
