package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const fabricAPIHash = "7196f2d8700cf906676db98cc13cd4b98267c4ca4ba3e8c516e62070b21a5a3a"
const mc26 = "26.1.2"
const loader26 = "0.19.3"

func fabricMeta(id string) []byte {
	b, _ := json.MarshalIndent(map[string]any{"schemaVersion": 1, "id": id, "version": "0.1.0", "entrypoints": map[string][]string{"main": {"studio.Mod"}}, "depends": map[string]string{"minecraft": mc26, "fabricloader": ">=" + loader26, "java": ">=25", "fabric-api": ">=0.155.2"}}, "", "  ")
	return b
}
func fabricSources(r *os.Root, id, cmd, msg string) (map[string]any, error) {
	if id == "" {
		id = "studio_hello"
	}
	if cmd == "" {
		cmd = "hello"
	}
	if msg == "" {
		msg = "Hello from Studio!"
	}
	if !modIDPattern.MatchString(id) || !cmdNamePattern.MatchString(cmd) || len(msg) > 240 {
		return nil, refused
	}
	if _, e := r.Lstat(id); !os.IsNotExist(e) {
		return nil, errors.New("Выберите новый mod_id")
	}
	text, _ := json.Marshal(msg)
	src := fmt.Sprintf(`package studio;
import net.fabricmc.api.ModInitializer;
import net.fabricmc.fabric.api.command.v2.CommandRegistrationCallback;
import net.minecraft.commands.Commands;
import net.minecraft.network.chat.Component;
public final class Mod implements ModInitializer {
 public void onInitialize() {
  CommandRegistrationCallback.EVENT.register((dispatcher,registry,environment) ->
    dispatcher.register(Commands.literal("%s").executes(context -> {
      context.getSource().sendSuccess(() -> Component.literal(%s),false);
      return 1;
    })));
 }
}
`, cmd, text)
	files := map[string][]byte{"src/main/java/studio/Mod.java": []byte(src), "src/main/resources/fabric.mod.json": fabricMeta(id), "README.md": []byte("Fabric 26.1.2, Loader 0.19.3, Fabric API 0.155.2+26.1.2. Build in Studio with JDK 25 and local Gradle cache. Command /" + cmd)}
	for p, b := range files {
		if e := insertBytes(r, id+"/"+p, b, ""); e != nil {
			return nil, e
		}
	}
	return map[string]any{"project_dir": id, "command": cmd, "loader": "fabric", "mc_version": mc26}, nil
}
func cachedJar(group, name, version string) (string, error) {
	home, _ := os.UserHomeDir()
	m, _ := filepath.Glob(filepath.Join(home, ".gradle", "caches", "modules-2", "files-2.1", group, name, version, "*", name+"-"+version+".jar"))
	if len(m) != 1 {
		return "", fmt.Errorf("Нужен локальный %s %s", name, version)
	}
	return m[0], nil
}
func buildFabric(ctx context.Context, r *os.Root, id string) (map[string]any, int, error) {
	if !modIDPattern.MatchString(id) {
		return nil, -1, refused
	}
	dir, e := os.MkdirTemp("", "las-fabric-")
	if e != nil {
		return nil, -1, e
	}
	defer os.RemoveAll(dir)
	tmp, e := os.OpenRoot(dir)
	if e != nil {
		return nil, -1, e
	}
	defer tmp.Close()
	// Never evaluate workspace Gradle scripts, plugins, wrappers or annotation processors.
	for _, p := range []string{"src/main/java/studio/Mod.java", "src/main/resources/fabric.mod.json"} {
		txt, e := readText(r, id+"/"+p)
		if e != nil {
			return nil, -1, e
		}
		if strings.HasSuffix(p, ".json") && txt != string(fabricMeta(id)) {
			return nil, -1, errors.New("Метаданные Fabric не совпадают")
		}
		if e = insertBytes(tmp, p, []byte(txt), ""); e != nil {
			return nil, -1, e
		}
	}
	home, _ := os.UserHomeDir()
	loom := filepath.Join(home, ".gradle", "caches", "fabric-loom", mc26)
	var info struct{ ID string }
	data, e := os.ReadFile(filepath.Join(loom, "mojang_minecraft_info.json"))
	if e != nil || json.Unmarshal(data, &info) != nil || info.ID != mc26 {
		return nil, -1, errors.New("Нужен готовый кэш Loom 26.1.2")
	}
	deps := []string{filepath.Join(loom, "minecraft-common.jar")}
	for _, d := range [][3]string{{"net.fabricmc", "fabric-loader", loader26}, {"net.fabricmc.fabric-api", "fabric-command-api-v2", "3.0.5+e2bdee784c"}, {"net.fabricmc.fabric-api", "fabric-api-base", "2.0.3+ece063234c"}, {"com.mojang", "brigadier", "1.3.10"}} {
		p, e := cachedJar(d[0], d[1], d[2])
		if e != nil {
			return nil, -1, e
		}
		deps = append(deps, p)
	}
	for i, p := range deps {
		if strings.ContainsAny(p, "'\r\n") {
			return nil, -1, refused
		}
		deps[i] = "'" + filepath.ToSlash(p) + "'"
	}
	build := "plugins { id 'java' }\nversion='0.1.0'\ndependencies { compileOnly files(" + strings.Join(deps, ",") + ") }\ncompileJava { options.release=25; options.encoding='UTF-8'; options.compilerArgs.add('-proc:none') }\n"
	for p, v := range map[string]string{"settings.gradle": "rootProject.name='" + id + "'", "build.gradle": build} {
		if e := insertBytes(tmp, p, []byte(v), ""); e != nil {
			return nil, -1, e
		}
	}
	launcher, _ := filepath.Glob(filepath.Join(home, ".gradle", "wrapper", "dists", "gradle-9.5.1-bin", "*", "gradle-9.5.1", "lib", "gradle-gradle-cli-main-9.5.1.jar"))
	if len(launcher) == 0 {
		return nil, -1, errors.New("Нужен локальный Gradle 9.5.1")
	}
	java, e := resolveAllowedExecutable(dir, "java")
	if e != nil {
		return nil, -1, e
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, java, "-jar", launcher[0], "--offline", "--no-daemon", "--max-workers=2", "--console=plain", "-Dorg.gradle.jvmargs=-Xmx384m", "jar")
	c.Dir = dir
	c.Env = []string{"HOME=" + dir, "GRADLE_USER_HOME=" + filepath.Join(dir, "cache"), "PATH=" + filepath.Dir(java) + string(os.PathListSeparator) + "/usr/bin", "SystemRoot=" + os.Getenv("SystemRoot"), "TMP=" + dir, "TEMP=" + dir}
	if runtime.GOOS == "darwin" {
		c.Env = append(c.Env, "LANG=en_US.UTF-8")
	}
	log := cappedBuffer{new(bytes.Buffer), 5000}
	c.Stdout = &log
	c.Stderr = &log
	if e = c.Run(); e != nil {
		return nil, -1, fmt.Errorf("Gradle: %w %s", e, log.buf.String())
	}
	p := "build/libs/" + id + "-0.1.0.jar"
	b, e := readBounded(tmp, p, 8<<20)
	if e != nil {
		return nil, -1, e
	}
	m, e := verifyJarBytes(id+"/"+p, b)
	if e != nil {
		return nil, -1, e
	}
	if e = insertBytes(r, id+"/"+p, b, ""); e != nil {
		return nil, -1, e
	}
	m["gradle"] = "9.5.1 offline"
	m["fabric_loader"] = loader26
	m["build_status"] = "BUILD SUCCESSFUL"
	return m, 0, nil
}
func (s *Studio) installBytes(p string, jar []byte, mc, loader string, dry bool) (map[string]any, error) {
	m, e := verifyJarBytes(p, jar)
	if e != nil {
		return nil, e
	}
	if loader != "fabric" || m["loader"] != loader || !mcVerPattern.MatchString(mc) || !modIDPattern.MatchString(fmt.Sprint(m["mod_id"])) || m["bytecode_java"].(int) > requiredJavaMajor(mc) {
		return nil, refused
	}
	key := "localai-" + mc + "-fabric"
	root := s.minecraftBaseDir()
	game := filepath.Join(root, "profiles", key)
	dst := "profiles/" + key + "/mods/" + filepath.Base(p)
	res := map[string]any{"dry_run": dry, "profile_id": key, "installed_jar": filepath.Join(root, dst), "jar_sha256": m["sha256"]}
	if dry {
		return res, nil
	}
	r, e := os.OpenRoot(root)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	version := "fabric-loader-" + loader26 + "-" + mc
	v, e := readBounded(r, "versions/"+version+"/"+version+".json", 2<<20)
	var spec struct{ ID, InheritsFrom, MainClass string }
	if e != nil || json.Unmarshal(v, &spec) != nil || spec.ID != version || spec.InheritsFrom != mc || spec.MainClass != "net.fabricmc.loader.impl.launch.knot.KnotClient" {
		return nil, fmt.Errorf("Сначала установите официальный профиль %s", version)
	}
	var api []byte
	apiDest := "profiles/" + key + "/mods/fabric-api-0.155.2+26.1.2.jar"
	if mc == mc26 {
		path, e := cachedJar("net.fabricmc.fabric-api", "fabric-api", "0.155.2+26.1.2")
		if e != nil {
			return nil, e
		}
		cache, e := os.OpenRoot(filepath.Dir(path))
		if e != nil {
			return nil, e
		}
		defer cache.Close()
		api, e = readBounded(cache, filepath.Base(path), 4<<20)
		if e != nil || digest(string(api)) != fabricAPIHash {
			return nil, errors.New("Проверка SHA-256 Fabric API не пройдена")
		}
		if _, e := r.Lstat("profiles/" + key); !os.IsNotExist(e) {
			return nil, errors.New("Папка профиля занята, существующая установка сохранена")
		}
	}
	const file = "launcher_profiles.json"
	old, e := readText(r, file)
	if e != nil {
		return nil, e
	}
	var doc map[string]json.RawMessage
	var profiles map[string]json.RawMessage
	if json.Unmarshal([]byte(old), &doc) != nil || json.Unmarshal(doc["profiles"], &profiles) != nil || profiles == nil || profiles[key] != nil {
		return nil, errors.New("Профиль занят или отсутствует корректный launcher_profiles.json")
	}
	profiles[key], _ = json.Marshal(map[string]string{"name": "Local AI " + mc, "type": "custom", "gameDir": game, "lastVersionId": version})
	doc["profiles"], _ = json.Marshal(profiles)
	newFile, _ := json.MarshalIndent(doc, "", "  ")
	backup := file + ".bak-" + secret()[:10]
	if e = insertBytes(r, backup, []byte(old), ""); e != nil {
		return nil, e
	}
	if len(api) > 0 {
		if e = insertBytes(r, apiDest, api, ""); e != nil {
			return nil, e
		}
		res["fabric_api"] = apiDest
		res["fabric_api_sha256"] = fabricAPIHash
	}
	if e = insertBytes(r, dst, jar, ""); e != nil {
		if len(api) > 0 {
			r.Remove(apiDest)
		}
		return nil, e
	}
	if e = insertBytes(r, file, newFile, digest(old)); e != nil {
		r.Remove(dst)
		if len(api) > 0 {
			r.Remove(apiDest)
		}
		return nil, e
	}
	res["installed"] = true
	res["loader_id"] = version
	res["backup"] = backup
	return res, nil
}
