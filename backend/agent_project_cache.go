package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Deliberately limited public SQLite ecosystem support. An offline manifest
// cannot establish whether an arbitrary cached GitHub repository is public.
// Do not treat arbitrary cache content, private modules, or remote downloads
// as eligible. This list names public modules, not blanket domain grants.
var cachedSQLitePublicModules = map[string]bool{
	"modernc.org/sqlite": true, "modernc.org/libc": true, "modernc.org/mathutil": true, "modernc.org/memory": true,
	"modernc.org/cc/v4": true, "modernc.org/ccgo/v4": true, "modernc.org/fileutil": true, "modernc.org/gc/v2": true,
	"modernc.org/goabi0": true, "modernc.org/opt": true, "modernc.org/sortutil": true, "modernc.org/strutil": true, "modernc.org/token": true,
	"github.com/dustin/go-humanize": true, "github.com/google/pprof": true, "github.com/google/uuid": true, "github.com/mattn/go-isatty": true,
	"github.com/ncruces/go-strftime": true, "github.com/remyoudompheng/bigfft": true,
	"golang.org/x/exp": true, "golang.org/x/mod": true, "golang.org/x/sync": true, "golang.org/x/sys": true, "golang.org/x/tools": true,
}

// Exact versions/checksums already pinned by this app's public dependency lock.
// An arbitrary user's manifest must match these known public pins too: cached
// ZIP bytes are not proof that a similarly named private repository is public.
const cachedSQLiteKnownSums = `github.com/dustin/go-humanize v1.0.1 h1:GzkhY7T5VNhEkwH0PVJgjz+fX1rhBrR7pRT3mDkpeCY=
github.com/dustin/go-humanize v1.0.1/go.mod h1:Mu1zIs6XwVuF/gI1OepvI0qD18qycQx+mFykh5fBlto=
github.com/google/pprof v0.0.0-20250317173921-a4b03ec1a45e h1:ijClszYn+mADRFY17kjQEVQ1XRhq2/JR1M3sGqeJoxs=
github.com/google/pprof v0.0.0-20250317173921-a4b03ec1a45e/go.mod h1:boTsfXsheKC2y+lKOCMpSfarhxDeIzfZG1jqGcPl3cA=
github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=
github.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=
github.com/mattn/go-isatty v0.0.20 h1:xfD0iDuEKnDkl03q4limB+vH+GxLEtL/jb4xVJSWWEY=
github.com/mattn/go-isatty v0.0.20/go.mod h1:W+V8PltTTMOvKvAeJH7IuucS94S2C6jfK/D7dTCTo3Y=
github.com/ncruces/go-strftime v0.1.9 h1:bY0MQC28UADQmHmaF5dgpLmImcShSi2kHU9XLdhx/f4=
github.com/ncruces/go-strftime v0.1.9/go.mod h1:Fwc5htZGVVkseilnfgOVb9mKy6w1naJmn9CehxcKcls=
github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec h1:W09IVJc94icq4NjY3clb7Lk8O1qJ8BdBEF8z0ibU0rE=
github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec/go.mod h1:qqbHyh8v60DhA7CoWK5oRCqLrMHRGoxYCSS9EjAz6Eo=
golang.org/x/exp v0.0.0-20250620022241-b7579e27df2b h1:M2rDM6z3Fhozi9O7NWsxAkg/yqS/lQJ6PmkyIV3YP+o=
golang.org/x/exp v0.0.0-20250620022241-b7579e27df2b/go.mod h1:3//PLf8L/X+8b4vuAfHzxeRUl04Adcb341+IGKfnqS8=
golang.org/x/mod v0.27.0 h1:kb+q2PyFnEADO2IEF935ehFUXlWiNjJWtRNgBLSfbxQ=
golang.org/x/mod v0.27.0/go.mod h1:rWI627Fq0DEoudcK+MBkNkCe0EetEaDSwJJkCcjpazc=
golang.org/x/sync v0.16.0 h1:ycBJEhp9p4vXvUZNszeOq0kGTPghopOL8q0fq3vstxw=
golang.org/x/sync v0.16.0/go.mod h1:1dzgHSNfp02xaA81J2MS99Qcpr2w7fw1gpm99rleRqA=
golang.org/x/sys v0.6.0/go.mod h1:oPkhp1MJrh7nUepCBck5+mAzfO9JrbApNNgaTdGDITg=
golang.org/x/sys v0.36.0 h1:KVRy2GtZBrk1cBYA7MKu5bEZFxQk4NIDV6RLVcC8o0k=
golang.org/x/sys v0.36.0/go.mod h1:OgkHotnGiDImocRcuBABYBEXf8A9a87e/uXjp9XT3ks=
golang.org/x/tools v0.36.0 h1:kWS0uv/zsvHEle1LbV5LE8QujrxB3wfQyxHfhOk0Qkg=
golang.org/x/tools v0.36.0/go.mod h1:WBDiHKJK8YgLHlcQPYQzNCkUxUypCaa5ZegCVutKm+s=
modernc.org/cc/v4 v4.26.5 h1:xM3bX7Mve6G8K8b+T11ReenJOT+BmVqQj0FY5T4+5Y4=
modernc.org/cc/v4 v4.26.5/go.mod h1:uVtb5OGqUKpoLWhqwNQo/8LwvoiEBLvZXIQ/SmO6mL0=
modernc.org/ccgo/v4 v4.28.1 h1:wPKYn5EC/mYTqBO373jKjvX2n+3+aK7+sICCv4Fjy1A=
modernc.org/ccgo/v4 v4.28.1/go.mod h1:uD+4RnfrVgE6ec9NGguUNdhqzNIeeomeXf6CL0GTE5Q=
modernc.org/fileutil v1.3.40 h1:ZGMswMNc9JOCrcrakF1HrvmergNLAmxOPjizirpfqBA=
modernc.org/fileutil v1.3.40/go.mod h1:HxmghZSZVAz/LXcMNwZPA/DRrQZEVP9VX0V4LQGQFOc=
modernc.org/gc/v2 v2.6.5 h1:nyqdV8q46KvTpZlsw66kWqwXRHdjIlJOhG6kxiV/9xI=
modernc.org/gc/v2 v2.6.5/go.mod h1:YgIahr1ypgfe7chRuJi2gD7DBQiKSLMPgBQe9oIiito=
modernc.org/goabi0 v0.2.0 h1:HvEowk7LxcPd0eq6mVOAEMai46V+i7Jrj13t4AzuNks=
modernc.org/goabi0 v0.2.0/go.mod h1:CEFRnnJhKvWT1c1JTI3Avm+tgOWbkOu5oPA8eH8LnMI=
modernc.org/libc v1.66.10 h1:yZkb3YeLx4oynyR+iUsXsybsX4Ubx7MQlSYEw4yj59A=
modernc.org/libc v1.66.10/go.mod h1:8vGSEwvoUoltr4dlywvHqjtAqHBaw0j1jI7iFBTAr2I=
modernc.org/mathutil v1.7.1 h1:GCZVGXdaN8gTqB1Mf/usp1Y/hSqgI2vAGGP4jZMCxOU=
modernc.org/mathutil v1.7.1/go.mod h1:4p5IwJITfppl0G4sUEDtCr4DthTaT47/N3aT6MhfgJg=
modernc.org/memory v1.11.0 h1:o4QC8aMQzmcwCK3t3Ux/ZHmwFPzE6hf2Y5LbkRs+hbI=
modernc.org/memory v1.11.0/go.mod h1:/JP4VbVC+K5sU2wZi9bHoq2MAkCnrt2r98UGeSK7Mjw=
modernc.org/opt v0.1.4 h1:2kNGMRiUjrp4LcaPuLY2PzUfqM/w9N23quVwhKt5Qm8=
modernc.org/opt v0.1.4/go.mod h1:03fq9lsNfvkYSfxrfUhZCWPk1lm4cq4N+Bh//bEtgns=
modernc.org/sortutil v1.2.1 h1:+xyoGf15mM3NMlPDnFqrteY07klSFxLElE2PVuWIJ7w=
modernc.org/sortutil v1.2.1/go.mod h1:7ZI3a3REbai7gzCLcotuw9AC4VZVpYMjDzETGsSMqJE=
modernc.org/sqlite v1.39.1 h1:H+/wGFzuSCIEVCvXYVHX5RQglwhMOvtHSv+VtidL2r4=
modernc.org/sqlite v1.39.1/go.mod h1:9fjQZ0mB1LLP0GYrp39oOJXx/I2sxEnZtzCmEQIKvGE=
modernc.org/strutil v1.2.1 h1:UneZBkQA+DX2Rp35KcM69cSsNES9ly8mQWD71HKlOA0=
modernc.org/strutil v1.2.1/go.mod h1:EHkiggD70koQxjVdSBM3JKM7k6L0FbGE5eymy9i3B9A=
modernc.org/token v1.1.0 h1:Xl7Ap9dKaEs5kLoOQeQmPWevfnk/DM5qcLcYlA8ys6Y=
modernc.org/token v1.1.0/go.mod h1:UGzOrNV1mAFSEB63lOFHIpNRUVMvYTc6yu1SMY/XTDM=`

func knownCachePin(path, version, h string, mod bool) bool {
	if mod {
		version += "/go.mod"
	}
	key := path + " " + version + " " + h
	for _, line := range strings.Split(cachedSQLiteKnownSums, "\n") {
		if line == key {
			return true
		}
	}
	return false
}

const cacheMaxCompressed = 96 << 20
const cacheMaxUncompressed = 512 << 20
const cacheMaxZip = 64 << 20
const cacheMaxSingleFile = 32 << 20

var cachedGoVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:[-+][A-Za-z0-9.+-]+)?$`)

type cachedModulePin struct {
	Path, Version, ModH1, ZipH1 string
	Required                    bool
}
type projectCachePlan struct {
	Fingerprint string
	Pins        []cachedModulePin
}

func (p projectCachePlan) names() []string {
	a := make([]string, 0, len(p.Pins))
	for _, m := range p.Pins {
		a = append(a, m.Path+"@"+m.Version)
	}
	return a
}

func validH1(s string) bool {
	if !strings.HasPrefix(s, "h1:") {
		return false
	}
	b, e := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, "h1:"))
	return e == nil && len(b) == sha256.Size && "h1:"+base64.StdEncoding.EncodeToString(b) == s
}
func cacheKey(path, version string) string { return path + "@" + version }

// The root module is parsed conservatively. Reject all replacements (including
// local path escapes), toolchain selection, and arbitrary/non-allowlisted deps.
// The Go compiler still performs normal full go.mod validation later.
func cachedModuleRequirements(mod string) (map[string]bool, error) {
	req := map[string]bool{}
	inReq := false
	module := false
	for _, line := range strings.Split(mod, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if !inReq {
			switch f[0] {
			case "module":
				if len(f) != 2 || module {
					return nil, refused
				}
				module = true
				continue
			case "go":
				if len(f) != 2 {
					return nil, refused
				}
				continue
			case "require":
				if len(f) == 2 && f[1] == "(" {
					inReq = true
					continue
				}
				f = f[1:]
			default:
				return nil, errors.New("Офлайн-кэш допускает только module/go/require: replace, toolchain и другие директивы не разрешены")
			}
		} else if len(f) == 1 && f[0] == ")" {
			inReq = false
			continue
		}
		if len(f) != 2 || !cachedSQLitePublicModules[f[0]] || !cachedGoVersion.MatchString(f[1]) {
			return nil, errors.New("Офлайн-кэш сейчас поддерживает только известные публичные модули экосистемы SQLite с точными версиями")
		}
		k := cacheKey(f[0], f[1])
		if req[k] {
			return nil, refused
		}
		req[k] = true
	}
	if inReq || !module || len(req) == 0 {
		return nil, errors.New("Нужен корректный go.mod с явными зависимостями")
	}
	return req, nil
}

func parseProjectCacheManifest(mod, sum string) (projectCachePlan, error) {
	var plan projectCachePlan
	req, e := cachedModuleRequirements(mod)
	if e != nil {
		return plan, e
	}
	pins := map[string]*cachedModulePin{}
	for _, line := range strings.Split(sum, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 3 {
			return plan, errors.New("Некорректная строка go.sum")
		}
		path, v, h := f[0], f[1], f[2]
		moduleOnly := strings.HasSuffix(v, "/go.mod")
		v = strings.TrimSuffix(v, "/go.mod")
		if !cachedSQLitePublicModules[path] || !cachedGoVersion.MatchString(v) || !validH1(h) || !knownCachePin(path, v, h, moduleOnly) {
			return plan, errors.New("В go.sum найден модуль, версия или h1 вне известного публичного SQLite lock; кэш не импортируется")
		}
		k := cacheKey(path, v)
		p := pins[k]
		if p == nil {
			p = &cachedModulePin{Path: path, Version: v, Required: req[k]}
			pins[k] = p
		}
		if moduleOnly {
			if p.ModH1 != "" {
				return plan, refused
			}
			p.ModH1 = h
		} else {
			if p.ZipH1 != "" {
				return plan, refused
			}
			p.ZipH1 = h
		}
		if len(pins) > 48 {
			return plan, errors.New("Слишком много версий в go.sum (макс. 48)")
		}
	}
	for k := range req {
		p := pins[k]
		if p == nil || p.ModH1 == "" || p.ZipH1 == "" {
			return plan, fmt.Errorf("Нет обоих h1 checksum в go.sum для %s", k)
		}
	}
	for _, p := range pins {
		if p.ModH1 == "" {
			return plan, refused
		}
		plan.Pins = append(plan.Pins, *p)
	}
	sort.Slice(plan.Pins, func(i, j int) bool {
		return cacheKey(plan.Pins[i].Path, plan.Pins[i].Version) < cacheKey(plan.Pins[j].Path, plan.Pins[j].Version)
	})
	plan.Fingerprint = digest(fmt.Sprintf("go.mod:%d:%s\ngo.sum:%d:%s", len(mod), mod, len(sum), sum))
	return plan, nil
}

func projectCacheManifest(root *os.Root, cwd string) (projectCachePlan, error) {
	if root == nil {
		return projectCachePlan{}, refused
	}
	mod, e := readText(root, joinProjectPath(cwd, "go.mod"))
	if e != nil {
		return projectCachePlan{}, errors.New("Для офлайн-кэша нужен go.mod в выбранном cwd")
	}
	sum, e := readText(root, joinProjectPath(cwd, "go.sum"))
	if e != nil {
		return projectCachePlan{}, errors.New("Для офлайн-кэша нужен checksum-pinned go.sum")
	}
	return parseProjectCacheManifest(mod, sum)
}

// The approval stores this fingerprint in ApprovalRequest.Previous. The exact
// manifest is independently re-read before copying and after staging, so
// changing go.mod/go.sum between preview and confirmation fails closed.
func projectCheckApprovalFingerprint(root *os.Root, raw json.RawMessage) (string, error) {
	q, e := parseProjectCheck(root, raw)
	if e != nil {
		return "", e
	}
	return q.cachePlan.Fingerprint, nil
}

func h1Mod(data []byte) string {
	file := sha256.Sum256(data)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%x  go.mod\n", file)))
	return "h1:" + base64.StdEncoding.EncodeToString(sum[:])
}

// Go's h1 module hash is SHA-256 over sorted lines: hex SHA-256(content),
// two spaces, exact ZIP entry name, newline. Unlike trusting .ziphash sidecar,
// this recomputes from bytes and enforces a finite archive/path policy first.
func h1ModuleZip(ctx context.Context, b []byte, p cachedModulePin) (string, int64, error) {
	z, e := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if e != nil {
		return "", 0, e
	}
	if len(z.File) > 24000 {
		return "", 0, refused
	}
	prefix := p.Path + "@" + p.Version + "/"
	names := map[string]bool{}
	list := append([]*zip.File(nil), z.File...)
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	h := sha256.New()
	var total int64
	for _, f := range list {
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		n := f.Name
		rel := strings.TrimPrefix(n, prefix)
		clean := strings.TrimSuffix(rel, "/")
		lower := strings.ToLower(clean)
		if !strings.HasPrefix(n, prefix) || clean == "" || !fs.ValidPath(clean) || strings.ContainsAny(n, "\\:\r\n\x00") || names[lower] || f.Mode()&os.ModeSymlink != 0 {
			return "", 0, refused
		}
		names[lower] = true
		if f.FileInfo().IsDir() {
			if f.UncompressedSize64 != 0 {
				return "", 0, refused
			}
		} else if !f.Mode().IsRegular() {
			return "", 0, refused
		}
		if f.UncompressedSize64 > cacheMaxSingleFile || total+int64(f.UncompressedSize64) > cacheMaxUncompressed {
			return "", 0, errors.New("Архив модуля превышает безопасный предел распаковки")
		}
		r, e := f.Open()
		if e != nil {
			return "", 0, e
		}
		hf := sha256.New()
		nread, e := io.Copy(hf, io.LimitReader(r, int64(f.UncompressedSize64)+1))
		ce := r.Close()
		if e != nil || ce != nil || nread != int64(f.UncompressedSize64) {
			return "", 0, errors.New("Повреждён содержимое ZIP модуля")
		}
		total += nread
		_, _ = fmt.Fprintf(h, "%x  %s\n", hf.Sum(nil), n)
	}
	return "h1:" + base64.StdEncoding.EncodeToString(h.Sum(nil)), total, nil
}

type cachedImportStats struct {
	Modules      int    `json:"modules"`
	ZIPs         int    `json:"zip_files"`
	Bytes        int64  `json:"copied_bytes"`
	Uncompressed int64  `json:"verified_uncompressed_bytes"`
	MissingInfo  int    `json:"missing_optional_info"`
	Fingerprint  string `json:"manifest_sha256"`
}

func cacheWrite(dest, rel string, b []byte) error {
	p := filepath.Join(dest, filepath.FromSlash(rel))
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	n, e := f.Write(b)
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	if n != len(b) {
		return io.ErrShortWrite
	}
	return nil
}

// The exact public lock contains modernc.org/token, a legitimate module name
// that the general workspace's sensitive filename filter would reject. Cache
// paths are instead constructed only from validated known public module pins;
// every path component and final open are checked for symlinks/hardlinks.
func readPinnedCacheFile(r *os.Root, p cachedModulePin, ext string, limit int64) ([]byte, error) {
	if !cachedSQLitePublicModules[p.Path] || !cachedGoVersion.MatchString(p.Version) || !knownCachePin(p.Path, p.Version, p.ModH1, true) {
		return nil, refused
	}
	if ext != ".mod" && ext != ".info" && ext != ".zip" {
		return nil, refused
	}
	rel := p.Path + "/@v/" + p.Version + ext
	if !fs.ValidPath(rel) {
		return nil, refused
	}
	cur := "."
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		st, e := r.Lstat(cur)
		if e != nil {
			return nil, e
		}
		if st.Mode()&os.ModeSymlink != 0 || (!st.Mode().IsRegular() && !st.IsDir()) {
			return nil, refused
		}
	}
	before, e := r.Lstat(rel)
	if e != nil || !before.Mode().IsRegular() || before.Size() > limit {
		return nil, refused
	}
	f, e := r.Open(rel)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !os.SameFile(before, st) || !singleLink(f, st) {
		return nil, refused
	}
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, refused
	}
	return b, nil
}

// source is the already-bound default public Go cache/download root. The
// sandboxed subprocess will only receive dest (fresh scratch); no host cache
// path or environment is passed. Only verified .mod/.zip and freshly written
// ziphash+minimal info are copied. .lock, index lists, VCS and configs never are.
func importPinnedModuleCache(ctx context.Context, source *os.Root, dest string, plan projectCachePlan) (cachedImportStats, error) {
	stats := cachedImportStats{Fingerprint: plan.Fingerprint}
	for _, p := range plan.Pins {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		if !cachedSQLitePublicModules[p.Path] || !cachedGoVersion.MatchString(p.Version) || !validH1(p.ModH1) || !knownCachePin(p.Path, p.Version, p.ModH1, true) || (p.ZipH1 != "" && (!validH1(p.ZipH1) || !knownCachePin(p.Path, p.Version, p.ZipH1, false))) {
			return stats, refused
		}
		rel := p.Path + "/@v/" + p.Version
		mod, e := readPinnedCacheFile(source, p, ".mod", 256<<10)
		if e != nil || h1Mod(mod) != p.ModH1 {
			return stats, fmt.Errorf("Нет проверенного cached go.mod для %s", cacheKey(p.Path, p.Version))
		}
		if e = cacheWrite(dest, rel+".mod", mod); e != nil {
			return stats, e
		}
		stats.Bytes += int64(len(mod))
		stats.Modules++
		if info, e := readPinnedCacheFile(source, p, ".info", 32<<10); e == nil {
			var v struct {
				Version string
				Time    time.Time
			}
			if json.Unmarshal(info, &v) != nil || v.Version != p.Version || v.Time.IsZero() {
				return stats, fmt.Errorf("Некорректные cached метаданные для %s", cacheKey(p.Path, p.Version))
			}
			clean, _ := json.Marshal(v)
			if e = cacheWrite(dest, rel+".info", clean); e != nil {
				return stats, e
			}
			stats.Bytes += int64(len(clean))
		} else if p.Required {
			return stats, fmt.Errorf("Нет cached .info для %s", cacheKey(p.Path, p.Version))
		} else {
			stats.MissingInfo++
		}
		if p.ZipH1 == "" {
			continue
		}
		b, e := readPinnedCacheFile(source, p, ".zip", cacheMaxZip)
		if e != nil {
			return stats, fmt.Errorf("Нет локального ZIP для %s; сеть отключена", cacheKey(p.Path, p.Version))
		}
		if stats.Bytes+int64(len(b)) > cacheMaxCompressed {
			return stats, errors.New("Кэш превышает предел 96 МиБ")
		}
		h, n, e := h1ModuleZip(ctx, b, p)
		if e != nil || h != p.ZipH1 {
			return stats, fmt.Errorf("ZIP checksum не совпал или архив небезопасен: %s", cacheKey(p.Path, p.Version))
		}
		if stats.Uncompressed+n > cacheMaxUncompressed {
			return stats, errors.New("Кэш превышает предел 512 МиБ распакованных данных")
		}
		if e = cacheWrite(dest, rel+".zip", b); e != nil {
			return stats, e
		}
		if e = cacheWrite(dest, rel+".ziphash", []byte(h)); e != nil {
			return stats, e
		}
		stats.ZIPs++
		stats.Bytes += int64(len(b) + len(h))
		stats.Uncompressed += n
	}
	return stats, nil
}

func loadPinnedProjectCache(ctx context.Context, base string, plan projectCachePlan) (cachedImportStats, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return cachedImportStats{}, e
	}
	// Do not honor model-supplied paths, GOPATH/GOMODCACHE variables, or symlink
	// redirections of the standard cache. Unsupported setups fail closed.
	sourcePath := filepath.Join(home, "go", "pkg", "mod", "cache", "download")
	real, e := filepath.EvalSymlinks(sourcePath)
	if e != nil || real != sourcePath {
		return cachedImportStats{}, errors.New("Стандартный проверяемый Go cache недоступен; импорт не выполнен")
	}
	r, e := os.OpenRoot(real)
	if e != nil {
		return cachedImportStats{}, e
	}
	defer r.Close()
	return importPinnedModuleCache(ctx, r, filepath.Join(base, "gomodcache", "cache", "download"), plan)
}
