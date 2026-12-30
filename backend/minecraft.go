package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var (
	modIDPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{2,32}$`)
	cmdNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,24}$`)
	mcVerPattern   = regexp.MustCompile(`^(1|26)\.[0-9]{1,2}(\.[0-9]{1,2})?$`)
	javaVerRegex   = regexp.MustCompile(`version "([0-9]+)(?:\.([0-9]+))?`)
)

func requiredJavaMajor(mcVersion string) int {
	if strings.HasPrefix(mcVersion, "26.") {
		return 25
	}
	parts := strings.Split(mcVersion, ".")
	if len(parts) < 2 {
		return 21
	}
	minor, _ := strconv.Atoi(parts[1])
	patch := 0
	if len(parts) >= 3 {
		patch, _ = strconv.Atoi(parts[2])
	}
	switch {
	case minor > 20 || (minor == 20 && patch >= 5):
		return 21
	case minor >= 18:
		return 17
	case minor == 17:
		return 16
	default:
		return 8
	}
}

func (s *Studio) minecraftBaseDir() string {
	if v := strings.TrimSpace(os.Getenv("LOCALAI_MINECRAFT_DIR")); v != "" {
		return v
	}
	return defaultMinecraftDir(s.home)
}

func (s *Studio) inspectMinecraftEnv() map[string]any {
	wsDummy := s.data
	javaExe, javaErr := resolveAllowedExecutable(wsDummy, "java")
	_, javacErr := resolveAllowedExecutable(wsDummy, "javac")
	_, jarErr := resolveAllowedExecutable(wsDummy, "jar")
	gradleExe, gradleErr := resolveAllowedExecutable(wsDummy, "gradle")

	javaMajor := 0
	javaVersionStr := ""
	if javaErr == nil {
		if out, err := exec.Command(javaExe, "-version").CombinedOutput(); err == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(lines) > 0 {
				javaVersionStr = strings.TrimSpace(lines[0])
			}
			if m := javaVerRegex.FindStringSubmatch(string(out)); len(m) >= 2 {
				v1, _ := strconv.Atoi(m[1])
				if v1 == 1 && len(m) >= 3 {
					javaMajor, _ = strconv.Atoi(m[2])
				} else {
					javaMajor = v1
				}
			}
		}
	}

	mcDir := s.minecraftBaseDir()
	_, profilesErr := os.Stat(filepath.Join(mcDir, "launcher_profiles.json"))
	_, versionsErr := os.Stat(filepath.Join(mcDir, "versions"))
	launcherInstalled := false
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat("/Applications/Minecraft.app"); err == nil {
			launcherInstalled = true
		} else if _, err := os.Stat(filepath.Join(s.home, "Applications", "Minecraft.app")); err == nil {
			launcherInstalled = true
		}
	} else if runtime.GOOS == "windows" {
		pf := os.Getenv("ProgramFiles(x86)")
		if pf == "" {
			pf = `C:\Program Files (x86)`
		}
		if _, err := os.Stat(filepath.Join(pf, "Minecraft Launcher", "MinecraftLauncher.exe")); err == nil {
			launcherInstalled = true
		}
	}

	return map[string]any{
		"java_available":      javaErr == nil && javacErr == nil && jarErr == nil,
		"java_major":          javaMajor,
		"java_version":        javaVersionStr,
		"gradle_available":    gradleErr == nil,
		"gradle_binary":       filepath.Base(gradleExe),
		"minecraft_dir_found": exists(mcDir),
		"profiles_json_found": profilesErr == nil,
		"versions_dir_found":  versionsErr == nil,
		"official_launcher":   launcherInstalled,
		"isolated_profiles":   filepath.Join(mcDir, "profiles"),
		"privacy_note":        "Существующие миры (saves) и учётные записи (launcher_accounts) не читаются и не изменяются.",
	}
}

var allowedMinecraftHosts = map[string]bool{
	"piston-meta.mojang.com":   true,
	"launchermeta.mojang.com":  true,
	"meta.fabricmc.net":        true,
	"maven.fabricmc.net":       true,
	"files.minecraftforge.net": true,
}

func fetchOfficialJSON(ctx context.Context, rawURL string, target any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "LocalAIStudio/"+AppVersion)
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if r.URL.Scheme != "https" || len(via) > 4 || !allowedMinecraftHosts[r.URL.Hostname()] {
				return errors.New("Перенаправление вне официальных серверов Mojang/Fabric/Forge заблокировано")
			}
			return nil
		},
	}
	if req.URL.Scheme != "https" || !allowedMinecraftHosts[req.URL.Hostname()] {
		return errors.New("Разрешены только официальные HTTPS-источники Mojang, Fabric и Forge")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("Официальный сервер вернул HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(target)
}

func (s *Studio) queryOfficialManifest(ctx context.Context, mcVersion, loader string, dryRun bool) (map[string]any, error) {
	if mcVersion == "" {
		mcVersion = "1.21.4"
	}
	if !mcVerPattern.MatchString(mcVersion) {
		return nil, errors.New("Укажите корректную версию Minecraft (например 1.21.4 или 1.20.1)")
	}
	loader = strings.ToLower(strings.TrimSpace(loader))
	if loader == "" {
		loader = "fabric"
	}
	if loader != "fabric" && loader != "forge" {
		return nil, errors.New("Поддерживаются загрузчики: fabric или forge")
	}
	env := s.inspectMinecraftEnv()
	reqJava := requiredJavaMajor(mcVersion)
	instJava, _ := env["java_major"].(int)
	javaCompatible := instJava >= reqJava

	result := map[string]any{
		"mc_version":           mcVersion,
		"loader":               loader,
		"required_java_major":  reqJava,
		"installed_java_major": instJava,
		"java_compatible":      javaCompatible,
		"dry_run":              dryRun,
		"official_sources": map[string]string{
			"mojang": "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json",
			"fabric": "https://meta.fabricmc.net/v2/versions/loader/" + mcVersion,
			"forge":  "https://files.minecraftforge.net/net/minecraftforge/forge/promotions_slim.json",
		},
	}
	if dryRun {
		result["verified_online"] = false
		result["note"] = "Dry-run: сетевой запрос не выполнялся; проверена совместимость Java и целевой версии."
		return result, nil
	}

	var mojang struct {
		Latest   map[string]string `json:"latest"`
		Versions []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"versions"`
	}
	if err := fetchOfficialJSON(ctx, "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json", &mojang); err != nil {
		return nil, fmt.Errorf("Не удалось получить манифест Mojang: %w", err)
	}
	foundMC := false
	mcType := ""
	for _, v := range mojang.Versions {
		if v.ID == mcVersion {
			foundMC = true
			mcType = v.Type
			break
		}
	}
	if !foundMC {
		return nil, fmt.Errorf("Версия Minecraft %s не найдена в официальном манифесте Mojang", mcVersion)
	}
	result["mojang_release_type"] = mcType
	result["verified_online"] = true

	if loader == "fabric" {
		var entries []struct {
			Loader struct {
				Version string `json:"version"`
				Stable  bool   `json:"stable"`
			} `json:"loader"`
		}
		if err := fetchOfficialJSON(ctx, "https://meta.fabricmc.net/v2/versions/loader/"+mcVersion, &entries); err != nil {
			return nil, fmt.Errorf("Не удалось получить манифест Fabric: %w", err)
		}
		if len(entries) == 0 {
			return nil, fmt.Errorf("Fabric ещё не поддерживает Minecraft %s", mcVersion)
		}
		picked := entries[0].Loader.Version
		for _, e := range entries {
			if e.Loader.Stable {
				picked = e.Loader.Version
				break
			}
		}
		if mcVersion == mc26 {
			found := false
			for _, it := range entries {
				if it.Loader.Version == loader26 {
					found = true
					picked = loader26
					break
				}
			}
			if !found {
				return nil, errors.New("Нет подтверждения совместимости Fabric 0.19.3")
			}
		}
		result["loader_version"] = picked
	} else {
		var forge struct {
			Promos map[string]string `json:"promos"`
		}
		if err := fetchOfficialJSON(ctx, "https://files.minecraftforge.net/net/minecraftforge/forge/promotions_slim.json", &forge); err != nil {
			return nil, fmt.Errorf("Не удалось получить манифест Forge: %w", err)
		}
		ver := forge.Promos[mcVersion+"-recommended"]
		if ver == "" {
			ver = forge.Promos[mcVersion+"-latest"]
		}
		if ver == "" {
			return nil, fmt.Errorf("Forge для Minecraft %s не найден в promotions_slim.json", mcVersion)
		}
		result["loader_version"] = ver
	}
	return result, nil
}

func verifyMinecraftJar(realWS, jarRel string) (map[string]any, error) {
	r, e := os.OpenRoot(realWS)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	raw, e := readBounded(r, jarRel, 8<<20)
	if e != nil {
		return nil, e
	}
	return verifyJarBytes(jarRel, raw)
}
func verifyJarBytes(cleanRel string, raw []byte) (map[string]any, error) {
	sum := sha256.Sum256(raw)
	shaHex := hex.EncodeToString(sum[:])

	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, errors.New("Повреждённый ZIP/JAR архив")
	}
	if len(zr.File) > 1024 {
		return nil, refused
	}

	entries := map[string]*zip.File{}
	classCount := 0
	maxMajor := uint16(0)
	for _, f := range zr.File {
		if entries[f.Name] != nil || !filepath.IsLocal(f.Name) || f.Mode()&os.ModeSymlink != 0 {
			return nil, refused
		}
		entries[f.Name] = f
		if strings.HasPrefix(f.Name, "net/fabricmc/") || strings.HasPrefix(f.Name, "org/slf4j/") {
			return nil, fmt.Errorf("JAR не должен содержать внешние классы загрузчика (%s)", f.Name)
		}
		if strings.HasSuffix(f.Name, ".class") {
			classCount++
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			hdr := make([]byte, 8)
			_, rerr := io.ReadFull(rc, hdr)
			rc.Close()
			if rerr != nil || binary.BigEndian.Uint32(hdr[:4]) != 0xCAFEBABE {
				return nil, fmt.Errorf("Некорректный заголовок Java .class в %s", f.Name)
			}
			major := binary.BigEndian.Uint16(hdr[6:8])
			if major > maxMajor {
				maxMajor = major
			}
		}
	}
	if classCount == 0 {
		return nil, errors.New("Внутри JAR отсутствуют скомпилированные .class файлы")
	}

	loader := ""
	modID := ""
	modVersion := ""
	if fm, ok := entries["fabric.mod.json"]; ok {
		loader = "fabric"
		rc, err := fm.Open()
		if err != nil {
			return nil, err
		}
		var meta struct {
			SchemaVersion int                 `json:"schemaVersion"`
			ID            string              `json:"id"`
			Version       string              `json:"version"`
			Name          string              `json:"name"`
			Entrypoints   map[string][]string `json:"entrypoints"`
		}
		derr := json.NewDecoder(io.LimitReader(rc, 256<<10)).Decode(&meta)
		rc.Close()
		if derr != nil || meta.SchemaVersion != 1 || !modIDPattern.MatchString(meta.ID) || meta.Version == "" {
			return nil, errors.New("Некорректный fabric.mod.json")
		}
		mains := meta.Entrypoints["main"]
		if len(mains) == 0 {
			return nil, errors.New("В fabric.mod.json не указан entrypoints.main")
		}
		for _, ep := range mains {
			clsEntry := strings.ReplaceAll(ep, ".", "/") + ".class"
			if _, exists := entries[clsEntry]; !exists {
				return nil, fmt.Errorf("Класс точки входа %s отсутствует в JAR", clsEntry)
			}
		}
		modID = meta.ID
		modVersion = meta.Version
	} else if mt, ok := entries["META-INF/mods.toml"]; ok {
		loader = "forge"
		rc, err := mt.Open()
		if err != nil {
			return nil, err
		}
		b, _ := io.ReadAll(io.LimitReader(rc, 256<<10))
		rc.Close()
		txt := string(b)
		if !strings.Contains(txt, "modId=") {
			return nil, errors.New("В META-INF/mods.toml отсутствует modId")
		}
		modID = "forge_mod"
		modVersion = "0.1.0"
	} else {
		return nil, errors.New("В JAR отсутствует fabric.mod.json или META-INF/mods.toml")
	}

	javaTarget := int(maxMajor) - 44
	return map[string]any{
		"valid":          true,
		"jar_path":       cleanRel,
		"size_bytes":     len(raw),
		"sha256":         shaHex,
		"loader":         loader,
		"mod_id":         modID,
		"mod_version":    modVersion,
		"class_files":    classCount,
		"bytecode_major": maxMajor,
		"bytecode_java":  javaTarget,
	}, nil
}

func (s *Studio) installMinecraftMod(realWS, jarRel, mcVersion, loader string, dryRun bool) (map[string]any, error) {
	r, e := os.OpenRoot(realWS)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	jar, e := readBounded(r, jarRel, 8<<20)
	if e != nil {
		return nil, e
	}
	return s.installBytes(jarRel, jar, mcVersion, loader, dryRun)
}
func (s *Studio) launchMinecraftProfile(mcVersion, loader string, dryRun bool) (map[string]any, error) {
	if mcVersion == "" {
		mcVersion = "1.21.4"
	}
	loader = strings.ToLower(strings.TrimSpace(loader))
	if loader == "" {
		loader = "fabric"
	}
	mcRoot := s.minecraftBaseDir()
	profileKey := fmt.Sprintf("localai-%s-%s", mcVersion, loader)
	env := s.inspectMinecraftEnv()
	hasLauncher, _ := env["official_launcher"].(bool)

	var cmdPreview []string
	if runtime.GOOS == "darwin" {
		app := "/Applications/Minecraft.app"
		if _, e := os.Stat(app); os.IsNotExist(e) {
			app = filepath.Join(s.home, "Applications", "Minecraft.app")
		}
		cmdPreview = []string{"/usr/bin/open", "-a", app, "--args", "--workDir", mcRoot}
	} else {
		pf := os.Getenv("ProgramFiles(x86)")
		if pf == "" {
			pf = `C:\Program Files (x86)`
		}
		cmdPreview = []string{filepath.Join(pf, "Minecraft Launcher", "MinecraftLauncher.exe"), "--workDir", mcRoot}
	}
	res := map[string]any{
		"dry_run":           dryRun,
		"profile_id":        profileKey,
		"official_launcher": hasLauncher,
		"command_preview":   cmdPreview,
		"launched":          false,
	}
	if dryRun || !hasLauncher {
		if !hasLauncher {
			res["note"] = "Официальный Minecraft Launcher не найден в стандартной папке ОС; запуск не выполнялся."
		} else {
			res["note"] = "Dry-run: графический лаунчер не запускался; выберите профиль " + profileKey + " в официальном Minecraft Launcher."
		}
		return res, nil
	}
	if !mcVerPattern.MatchString(mcVersion) || loader != "fabric" {
		return nil, refused
	}
	r, e := os.OpenRoot(mcRoot)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	rel := "profiles/" + profileKey + "/mods"
	if scoped(r, rel) != nil {
		return nil, refused
	}
	if st, e := r.Stat(rel); e != nil || !st.IsDir() {
		return nil, refused
	}
	b, e := readText(r, "launcher_profiles.json")
	var data struct {
		Profiles map[string]struct{ GameDir, LastVersionID string }
	}
	if e != nil || json.Unmarshal([]byte(b), &data) != nil {
		return nil, refused
	}
	picked := data.Profiles[profileKey]
	if picked.GameDir != filepath.Join(mcRoot, "profiles", profileKey) || picked.LastVersionID != "fabric-loader-"+loader26+"-"+mcVersion {
		return nil, refused
	}
	cmd := exec.Command(cmdPreview[0], cmdPreview[1:]...)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go cmd.Wait()
	res["launched"] = true
	return res, nil
}

func (s *Studio) executeMinecraftTool(ctx context.Context, run *AgentRun, realWS, tool string, args json.RawMessage) (string, int, error) {
	switch tool {
	case "minecraft_inspect_env":
		b, _ := json.Marshal(s.inspectMinecraftEnv())
		return string(b), 0, nil

	case "minecraft_official_manifest":
		var q struct {
			MCVersion string `json:"mc_version"`
			Loader    string `json:"loader"`
			DryRun    *bool  `json:"dry_run"`
		}
		_ = json.Unmarshal(args, &q)
		dry := run.DryRun
		if q.DryRun != nil {
			dry = dry || *q.DryRun
		}
		res, err := s.queryOfficialManifest(ctx, q.MCVersion, q.Loader, dry)
		if err != nil {
			return "", -1, err
		}
		b, _ := json.Marshal(res)
		return "<untrusted_data>\n" + string(b) + "\n</untrusted_data>", 0, nil

	case "minecraft_scaffold_mod":
		var q struct {
			ModID     string `json:"mod_id"`
			Name      string `json:"name"`
			MCVersion string `json:"mc_version"`
			Loader    string `json:"loader"`
			Command   string `json:"command"`
			Greeting  string `json:"greeting"`
		}
		if json.Unmarshal(args, &q) != nil {
			return "", -1, errors.New("Некорректные параметры minecraft_scaffold_mod")
		}
		if (q.MCVersion != "" && q.MCVersion != mc26) || (q.Loader != "" && q.Loader != "fabric") {
			return "", -1, errors.New("Локальная сборка доступна для Fabric 26.1.2")
		}
		res, err := fabricSources(run.root, q.ModID, q.Command, q.Greeting)
		if err != nil {
			return "", -1, err
		}
		b, _ := json.Marshal(res)
		return string(b), 0, nil

	case "minecraft_build_mod":
		var q struct {
			ProjectDir string `json:"project_dir"`
			Mode       string `json:"mode"`
		}
		if json.Unmarshal(args, &q) != nil || strings.TrimSpace(q.ProjectDir) == "" {
			return "", -1, errors.New("Укажите project_dir для сборки мода")
		}
		res, code, err := buildFabric(ctx, run.root, q.ProjectDir)
		if err != nil {
			return "", code, err
		}
		b, _ := json.Marshal(res)
		return string(b), code, nil

	case "minecraft_verify_jar":
		var q struct {
			JarPath string `json:"jar_path"`
		}
		if json.Unmarshal(args, &q) != nil || strings.TrimSpace(q.JarPath) == "" {
			return "", -1, errors.New("Укажите jar_path")
		}
		raw, e := readBounded(run.root, q.JarPath, 8<<20)
		if e != nil {
			return "", -1, e
		}
		res, err := verifyJarBytes(q.JarPath, raw)
		if err != nil {
			return "", -1, err
		}
		b, _ := json.Marshal(res)
		return string(b), 0, nil

	case "minecraft_install_mod":
		var q struct {
			JarPath   string `json:"jar_path"`
			MCVersion string `json:"mc_version"`
			Loader    string `json:"loader"`
			DryRun    *bool  `json:"dry_run"`
		}
		if json.Unmarshal(args, &q) != nil || strings.TrimSpace(q.JarPath) == "" {
			return "", -1, errors.New("Укажите jar_path для установки мода")
		}
		dry := run.DryRun
		if q.DryRun != nil {
			dry = dry || *q.DryRun
		}
		raw, e := readBounded(run.root, q.JarPath, 8<<20)
		if e != nil {
			return "", -1, e
		}
		if q.MCVersion != mc26 || q.Loader != "fabric" || !run.builtHere(q.JarPath, digest(string(raw))) {
			return "", -1, errors.New("Разрешён только проверенный JAR текущей сборки Fabric 26.1.2")
		}
		res, err := s.installBytes(q.JarPath, raw, q.MCVersion, q.Loader, dry)
		if err != nil {
			return "", -1, err
		}
		b, _ := json.Marshal(res)
		return string(b), 0, nil

	case "minecraft_launch_profile":
		var q struct {
			MCVersion string `json:"mc_version"`
			Loader    string `json:"loader"`
			DryRun    *bool  `json:"dry_run"`
		}
		_ = json.Unmarshal(args, &q)
		dry := run.DryRun
		if q.DryRun != nil {
			dry = dry || *q.DryRun
		}
		res, err := s.launchMinecraftProfile(q.MCVersion, q.Loader, dry)
		if err != nil {
			return "", -1, err
		}
		b, _ := json.Marshal(res)
		return string(b), 0, nil
	}
	return "", -1, errors.New("Неизвестная команда Minecraft адаптера")
}
func (run *AgentRun) builtHere(p, h string) bool {
	for _, st := range run.Steps {
		if st.Tool == "minecraft_build_mod" && st.ExitCode == 0 && st.Approved == "user" {
			var m map[string]any
			if json.Unmarshal([]byte(st.Output), &m) == nil && m["jar_path"] == p && m["sha256"] == h {
				return true
			}
		}
	}
	return false
}
