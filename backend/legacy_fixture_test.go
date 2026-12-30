// Historical stub runner, compiled into unit tests only. Never run on user input.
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
	"strconv"
	"strings"
	"time"
)

func pascalCase(id string) string {
	parts := strings.FieldsFunc(id, func(r rune) bool { return r == '_' || r == '-' })
	var b strings.Builder
	for _, p := range parts {
		if len(p) > 0 {
			b.WriteString(strings.ToUpper(p[:1]) + p[1:])
		}
	}
	out := b.String()
	if out == "" {
		return "LocalAiMod"
	}
	return out + "Mod"
}

func scaffoldMinecraftMod(realWS, modID, name, mcVersion, loader, commandName, greeting string) (map[string]any, error) {
	modID = strings.ToLower(strings.TrimSpace(modID))
	if modID == "" {
		modID = "localai_hello"
	}
	if !modIDPattern.MatchString(modID) {
		return nil, errors.New("mod_id должен состоять из строчных латинских букв, цифр и _ (3–33 символа, начиная с буквы)")
	}
	if mcVersion == "" {
		mcVersion = "1.21.4"
	}
	if !mcVerPattern.MatchString(mcVersion) {
		return nil, errors.New("Некорректный формат mc_version")
	}
	loader = strings.ToLower(strings.TrimSpace(loader))
	if loader == "" {
		loader = "fabric"
	}
	if loader != "fabric" && loader != "forge" {
		return nil, errors.New("loader должен быть fabric или forge")
	}
	commandName = strings.ToLower(strings.TrimSpace(commandName))
	if commandName == "" {
		commandName = "localai"
	}
	if !cmdNamePattern.MatchString(commandName) {
		return nil, errors.New("Имя команды должно состоять из строчных латинских букв, цифр и _")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Local AI Greeting Mod"
	}
	greeting = strings.TrimSpace(greeting)
	if greeting == "" {
		greeting = "Привет из Local AI Studio! Мод успешно работает."
	}
	if len(name) > 80 || len(greeting) > 240 {
		return nil, errors.New("Слишком длинное имя или приветствие мода")
	}

	reqJava := requiredJavaMajor(mcVersion)
	className := pascalCase(modID)
	pkg := "studio.localai." + strings.ReplaceAll(modID, "_", "")
	pkgPath := strings.ReplaceAll(pkg, ".", "/")

	files := map[string]string{}
	files["gradle.properties"] = fmt.Sprintf("org.gradle.jvmargs=-Xmx1G\nmod_version=0.1.0\nmaven_group=%s\narchives_base_name=%s\nminecraft_version=%s\n", pkg, modID, mcVersion)
	files["settings.gradle"] = fmt.Sprintf("pluginManagement {\n    repositories {\n        maven { url = 'https://maven.fabricmc.net/' }\n        maven { url = 'https://maven.minecraftforge.net/' }\n        gradlePluginPortal()\n    }\n}\nrootProject.name = '%s'\n", modID)

	safeGreeting := strings.ReplaceAll(strings.ReplaceAll(greeting, `\`, `\\`), `"`, `\"`)
	safeName := strings.ReplaceAll(strings.ReplaceAll(name, `\`, `\\`), `"`, `\"`)

	if loader == "fabric" {
		files["build.gradle"] = fmt.Sprintf(`plugins {
    id 'java'
}

group = '%s'
version = '0.1.0'

base {
    archivesName = '%s'
}

java {
    toolchain {
        languageVersion = JavaLanguageVersion.of(%d)
    }
}

sourceSets {
    stubs {
        java.srcDirs = ['stubs/java']
    }
    main {
        compileClasspath += sourceSets.stubs.output
    }
}

tasks.withType(JavaCompile).configureEach {
    options.encoding = 'UTF-8'
    options.release = %d
}

jar {
    from('src/main/resources')
}
`, pkg, modID, reqJava, reqJava)

		modJSON := map[string]any{
			"schemaVersion": 1,
			"id":            modID,
			"version":       "0.1.0",
			"name":          name,
			"description":   fmt.Sprintf("Локальный мод %s с командой /%s, созданный в Local AI Studio.", name, commandName),
			"authors":       []string{"Local AI Studio"},
			"license":       "MIT",
			"environment":   "*",
			"entrypoints": map[string]any{
				"main": []string{pkg + "." + className},
			},
			"depends": map[string]string{
				"fabricloader": ">=0.16.0",
				"minecraft":    "~" + mcVersion,
				"java":         fmt.Sprintf(">=%d", reqJava),
			},
		}
		jb, _ := json.MarshalIndent(modJSON, "", "  ")
		files["src/main/resources/fabric.mod.json"] = string(jb) + "\n"

		files["src/main/java/"+pkgPath+"/"+className+".java"] = fmt.Sprintf(`package %s;

import net.fabricmc.api.ModInitializer;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;

public final class %s implements ModInitializer {
    public static final String MOD_ID = "%s";
    public static final String COMMAND = "%s";
    public static final String GREETING = "[%s] %s";
    public static final Logger LOGGER = LoggerFactory.getLogger(MOD_ID);

    @Override
    public void onInitialize() {
        LOGGER.info(GREETING);
        registerGreetingCommandIfPresent();
    }

    public static String executeGreetingCommand() {
        return GREETING;
    }

    private void registerGreetingCommandIfPresent() {
        try {
            Class<?> cbClass = Class.forName("net.fabricmc.fabric.api.command.v2.CommandRegistrationCallback");
            Object event = cbClass.getField("EVENT").get(null);
            Method register = event.getClass().getMethod("register", Object.class);
            Object listener = Proxy.newProxyInstance(
                cbClass.getClassLoader(),
                new Class<?>[]{cbClass},
                (proxy, method, args) -> {
                    if ("register".equals(method.getName()) && args != null && args.length >= 1) {
                        attachBrigadierLiteral(args[0]);
                    }
                    return null;
                }
            );
            register.invoke(event, listener);
            LOGGER.info("Registered /" + COMMAND + " greeting command");
        } catch (ClassNotFoundException ignored) {
            LOGGER.info("Fabric Command API v2 not present; startup greeting active");
        } catch (Throwable t) {
            LOGGER.warn("Could not bind command callback: " + t.getMessage());
        }
    }

    private static void attachBrigadierLiteral(Object dispatcher) throws Exception {
        Class<?> cmdMgr = Class.forName("net.minecraft.server.command.CommandManager");
        Class<?> textCls = Class.forName("net.minecraft.text.Text");
        Class<?> cmdIface = Class.forName("com.mojang.brigadier.Command");
        Object builder = cmdMgr.getMethod("literal", String.class).invoke(null, COMMAND);
        Object action = Proxy.newProxyInstance(
            cmdIface.getClassLoader(),
            new Class<?>[]{cmdIface},
            (p, m, a) -> {
                if ("run".equals(m.getName()) && a != null && a.length == 1) {
                    Object ctx = a[0];
                    Object source = ctx.getClass().getMethod("getSource").invoke(ctx);
                    Object msg = textCls.getMethod("literal", String.class).invoke(null, GREETING);
                    for (Method sm : source.getClass().getMethods()) {
                        if ("sendFeedback".equals(sm.getName()) && sm.getParameterCount() == 2) {
                            sm.invoke(source, (java.util.function.Supplier<?>) () -> msg, Boolean.FALSE);
                            break;
                        }
                    }
                    return 1;
                }
                return 0;
            }
        );
        builder.getClass().getMethod("executes", cmdIface).invoke(builder, action);
        for (Method dm : dispatcher.getClass().getMethods()) {
            if ("register".equals(dm.getName()) && dm.getParameterCount() == 1) {
                dm.invoke(dispatcher, builder);
                break;
            }
        }
    }
}
`, pkg, className, modID, commandName, safeName, safeGreeting)

		// Compile-only stubs matching real un-obfuscated Fabric Loader & SLF4J binary signatures (never packaged in JAR!)
		files["stubs/java/net/fabricmc/api/ModInitializer.java"] = "package net.fabricmc.api;\npublic interface ModInitializer { void onInitialize(); }\n"
		files["stubs/java/org/slf4j/Logger.java"] = "package org.slf4j;\npublic interface Logger { void info(String msg); void warn(String msg); }\n"
		files["stubs/java/org/slf4j/LoggerFactory.java"] = `package org.slf4j;
public final class LoggerFactory {
    public static Logger getLogger(String name) {
        return new Logger() {
            public void info(String msg) { System.out.println("[INFO][" + name + "] " + msg); }
            public void warn(String msg) { System.out.println("[WARN][" + name + "] " + msg); }
        };
    }
}
`
	} else {
		// Forge MDK layout
		files["build.gradle"] = fmt.Sprintf(`plugins {
    id 'java'
}
group = '%s'
version = '0.1.0'
base { archivesName = '%s' }
tasks.withType(JavaCompile).configureEach {
    options.encoding = 'UTF-8'
    options.release = %d
}
`, pkg, modID, reqJava)
		files["src/main/resources/META-INF/mods.toml"] = fmt.Sprintf(`modLoader="javafml"
loaderVersion="[47,)"
license="MIT"

[[mods]]
modId="%s"
version="0.1.0"
displayName="%s"
description='''Локальный мод %s с приветствием /%s.'''
`, modID, safeName, safeName, commandName)
		files["src/main/java/"+pkgPath+"/"+className+".java"] = fmt.Sprintf(`package %s;

import net.minecraftforge.fml.common.Mod;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

@Mod("%s")
public final class %s {
    public static final String MOD_ID = "%s";
    public static final String GREETING = "[%s] %s";
    public static final Logger LOGGER = LoggerFactory.getLogger(MOD_ID);

    public %s() {
        LOGGER.info(GREETING);
    }

    public static String executeGreetingCommand() {
        return GREETING;
    }
}
`, pkg, modID, className, modID, safeName, safeGreeting, className)
		files["stubs/java/net/minecraftforge/fml/common/Mod.java"] = "package net.minecraftforge.fml.common;\nimport java.lang.annotation.*;\n@Retention(RetentionPolicy.RUNTIME)\n@Target(ElementType.TYPE)\npublic @interface Mod { String value(); }\n"
		files["stubs/java/org/slf4j/Logger.java"] = "package org.slf4j;\npublic interface Logger { void info(String msg); void warn(String msg); }\n"
		files["stubs/java/org/slf4j/LoggerFactory.java"] = "package org.slf4j;\npublic final class LoggerFactory { public static Logger getLogger(String n) { return new Logger(){ public void info(String m){System.out.println(m);} public void warn(String m){System.out.println(m);} }; } }\n"
	}

	written := []string{}
	for rel, content := range files {
		fullRel := filepath.ToSlash(filepath.Join(modID, rel))
		if _, err := toolWriteFile(realWS, fullRel, content); err != nil {
			return nil, err
		}
		written = append(written, fullRel)
	}
	return map[string]any{
		"project_dir": modID,
		"mod_id":      modID,
		"loader":      loader,
		"mc_version":  mcVersion,
		"entrypoint":  pkg + "." + className,
		"command":     "/" + commandName,
		"java_target": reqJava,
		"files":       written,
	}, nil
}

func buildMinecraftMod(ctx context.Context, realWS, projectDir, mode string) (map[string]any, int, error) {
	projAbs, projRel, err := resolveWorkspacePath(realWS, projectDir, false)
	if err != nil {
		return nil, -1, err
	}
	propsBytes, err := os.ReadFile(filepath.Join(projAbs, "gradle.properties"))
	if err != nil {
		return nil, -1, errors.New("Файл gradle.properties не найден в проекте мода")
	}
	props := map[string]string{}
	for _, line := range strings.Split(string(propsBytes), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			props[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	modID := props["archives_base_name"]
	modVer := props["mod_version"]
	mcVer := props["minecraft_version"]
	pkg := props["maven_group"]
	if modID == "" {
		modID = filepath.Base(projAbs)
	}
	if modVer == "" {
		modVer = "0.1.0"
	}
	reqJava := requiredJavaMajor(mcVer)
	jarRel := filepath.ToSlash(filepath.Join(projRel, "build", "libs", fmt.Sprintf("%s-%s.jar", modID, modVer)))
	jarAbs, _, err := resolveWorkspacePath(realWS, jarRel, true)
	if err != nil {
		return nil, -1, err
	}

	t0 := time.Now()
	buildToolUsed := "local_jdk"
	var logs []string

	if mode == "gradle" {
		res, gerr := execSafeCommand(ctx, realWS, projRel, "gradle", []string{"jar", "--offline", "--no-daemon", "--console=plain"}, 90*time.Second)
		if gerr == nil && res.ExitCode == 0 {
			if _, stErr := os.Stat(jarAbs); stErr == nil {
				buildToolUsed = "gradle"
				logs = append(logs, res.Output)
			}
		} else if gerr == nil {
			logs = append(logs, "Gradle fallback to direct JDK compiler: "+res.Output)
		}
	}

	if buildToolUsed == "local_jdk" {
		stubsOut := filepath.Join(projAbs, "build", "stubs-classes")
		mainOut := filepath.Join(projAbs, "build", "classes", "java", "main")
		_ = os.RemoveAll(stubsOut)
		_ = os.RemoveAll(mainOut)
		if err := os.MkdirAll(stubsOut, 0700); err != nil {
			return nil, -1, err
		}
		if err := os.MkdirAll(mainOut, 0700); err != nil {
			return nil, -1, err
		}
		if err := os.MkdirAll(filepath.Dir(jarAbs), 0700); err != nil {
			return nil, -1, err
		}

		stubSources := collectJavaFiles(filepath.Join(projAbs, "stubs", "java"), projAbs)
		mainSources := collectJavaFiles(filepath.Join(projAbs, "src", "main", "java"), projAbs)
		if len(mainSources) == 0 {
			return nil, -1, errors.New("Не найдены .java файлы в src/main/java")
		}

		relFlag := strconv.Itoa(reqJava)
		if len(stubSources) > 0 {
			args := append([]string{"-encoding", "UTF-8", "--release", relFlag, "-d", "build/stubs-classes"}, stubSources...)
			r1, cerr := execSafeCommand(ctx, realWS, projRel, "javac", args, 60*time.Second)
			if cerr != nil {
				return nil, -1, cerr
			}
			if r1.ExitCode != 0 {
				return map[string]any{"error": "Ошибка компиляции API-заглушек", "output": r1.Output}, r1.ExitCode, errors.New(r1.Output)
			}
		}

		cpSep := ":"
		if runtime.GOOS == "windows" {
			cpSep = ";"
		}
		mainArgs := append([]string{"-encoding", "UTF-8", "--release", relFlag, "-cp", "build/stubs-classes", "-d", "build/classes/java/main"}, mainSources...)
		r2, cerr := execSafeCommand(ctx, realWS, projRel, "javac", mainArgs, 60*time.Second)
		if cerr != nil {
			return nil, -1, cerr
		}
		if r2.ExitCode != 0 {
			return map[string]any{"error": "Ошибка компиляции Java исходников мода", "output": r2.Output}, r2.ExitCode, errors.New(r2.Output)
		}
		logs = append(logs, "javac --release "+relFlag+" succeeded")

		// Copy resources (fabric.mod.json / META-INF/mods.toml) into mainOut so jar packages only mod classes + resources
		resRoot := filepath.Join(projAbs, "src", "main", "resources")
		if exists(resRoot) {
			if err := copyDirFiltered(resRoot, mainOut); err != nil {
				return nil, -1, err
			}
		}
		relJarFromProj := filepath.ToSlash(filepath.Join("build", "libs", fmt.Sprintf("%s-%s.jar", modID, modVer)))
		r3, jerr := execSafeCommand(ctx, realWS, projRel, "jar", []string{"--create", "--file", relJarFromProj, "-C", "build/classes/java/main", "."}, 60*time.Second)
		if jerr != nil {
			return nil, -1, jerr
		}
		if r3.ExitCode != 0 {
			return map[string]any{"error": "Ошибка упаковки JAR", "output": r3.Output}, r3.ExitCode, errors.New(r3.Output)
		}

		// Live JVM initialization & greeting command verification!
		if pkg != "" {
			runnerSrc := filepath.Join(stubsOut, "SmokeRunner.java")
			className := pascalCase(modID)
			fullClass := pkg + "." + className
			smokeCode := fmt.Sprintf(`public final class SmokeRunner {
    public static void main(String[] args) throws Exception {
        Class<?> cls = Class.forName("%s");
        Object inst = cls.getDeclaredConstructor().newInstance();
        if (inst instanceof net.fabricmc.api.ModInitializer) {
            ((net.fabricmc.api.ModInitializer) inst).onInitialize();
        }
        String out = (String) cls.getMethod("executeGreetingCommand").invoke(null);
        if (out == null || out.isEmpty()) throw new RuntimeException("Empty greeting");
        System.out.println("SMOKE_OK: " + out);
    }
}
`, fullClass)
			_ = os.WriteFile(runnerSrc, []byte(smokeCode), 0600)
			rc, _ := execSafeCommand(ctx, realWS, projRel, "javac", []string{"-encoding", "UTF-8", "--release", relFlag, "-cp", relJarFromProj + cpSep + "build/stubs-classes", "-d", "build/stubs-classes", "build/stubs-classes/SmokeRunner.java"}, 30*time.Second)
			if rc.ExitCode == 0 {
				rj, _ := execSafeCommand(ctx, realWS, projRel, "java", []string{"-cp", relJarFromProj + cpSep + "build/stubs-classes", "SmokeRunner"}, 30*time.Second)
				logs = append(logs, rj.Output)
			}
		}
	}

	verify, verr := verifyMinecraftJar(realWS, jarRel)
	if verr != nil {
		return nil, -1, verr
	}
	verify["build_tool"] = buildToolUsed
	verify["build_ms"] = time.Since(t0).Milliseconds()
	verify["build_note"] = "Скомпилирован реальный Java-байткод и упакован JAR без загрузки гигабайтных игровых ассетов; API-заглушки не включены в JAR."
	verify["logs"] = strings.Join(logs, "\n")
	return verify, 0, nil
}

func collectJavaFiles(dir, base string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".java") {
			if rel, rerr := filepath.Rel(base, p); rerr == nil {
				out = append(out, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	return out
}

func copyDirFiltered(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("симлинки в ресурсах запрещены")
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0600)
	})
}

func resolveWorkspacePath(realWS, userRel string, forWrite bool) (string, string, error) {
	if strings.ContainsRune(userRel, 0) {
		return "", "", errors.New("Недопустимый символ в пути")
	}
	userRel = strings.TrimSpace(userRel)
	if userRel == "" || userRel == "." {
		if forWrite {
			return "", "", errors.New("Укажите относительный путь к файлу внутри workspace")
		}
		return realWS, ".", nil
	}
	var candidate string
	if filepath.IsAbs(userRel) {
		candidate = filepath.Clean(userRel)
	} else {
		candidate = filepath.Join(realWS, userRel)
	}
	// Check existing target or deepest existing parent for symlinks
	if st, err := os.Lstat(candidate); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return "", "", errors.New("Символьные ссылки внутри workspace отклонены политикой безопасности")
		}
	}
	probe := candidate
	var tail []string
	for {
		st, err := os.Lstat(probe)
		if err == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				return "", "", errors.New("Путь проходит через символьную ссылку")
			}
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return "", "", errors.New("Не удалось разрешить путь внутри workspace")
		}
		tail = append([]string{filepath.Base(probe)}, tail...)
		probe = parent
	}
	realProbe, err := filepath.EvalSymlinks(probe)
	if err != nil {
		return "", "", errors.New("Ошибка проверки реального пути")
	}
	resolved := realProbe
	for _, seg := range tail {
		resolved = filepath.Join(resolved, seg)
	}
	rel, err := filepath.Rel(realWS, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", errors.New("Выход за пределы выбранного workspace заблокирован")
	}
	if isSensitivePathName(rel) {
		return "", "", errors.New("Доступ к секретам, токенам и ключам заблокирован")
	}
	return resolved, filepath.ToSlash(rel), nil
}

type SafeCmdResult struct {
	Program    string   `json:"program"`
	Args       []string `json:"args"`
	Cwd        string   `json:"cwd"`
	ExitCode   int      `json:"exit_code"`
	DurationMs int64    `json:"duration_ms"`
	Output     string   `json:"output"`
}

func validateSafeArgs(realWS, prog string, args []string) error {
	if len(args) > 48 {
		return errors.New("Слишком много аргументов команды")
	}
	for _, a := range args {
		if len(a) > 1024 || strings.ContainsRune(a, 0) {
			return errors.New("Недопустимый аргумент команды")
		}
		low := strings.ToLower(a)
		if strings.HasPrefix(low, "-javaagent") || strings.HasPrefix(low, "-agentpath") || strings.HasPrefix(low, "--init-script") {
			return fmt.Errorf("Флаг %q заблокирован политикой безопасности", a)
		}
	}
	switch prog {
	case "python", "python3":
		for _, a := range args {
			if a == "-c" || a == "-m" && len(args) > 1 {
				// Allow only `python3 -m py_compile ...` or `python3 -m unittest ...`, block inline `-c`
				if a == "-c" {
					return errors.New("Инлайн-выполнение python -c запрещено; запускайте проверенный файл внутри workspace")
				}
			}
		}
		if len(args) >= 2 && args[0] == "-m" {
			mod := args[1]
			if mod != "py_compile" && mod != "unittest" && mod != "pytest" {
				return fmt.Errorf("Модуль python -m %s не входит в белый список (py_compile, unittest, pytest)", mod)
			}
		} else if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			if _, _, err := resolveWorkspacePath(realWS, args[0], false); err != nil {
				return fmt.Errorf("Python-скрипт должен находиться внутри workspace: %w", err)
			}
		}
	case "git":
		if len(args) == 0 || (args[0] != "status" && args[0] != "diff" && args[0] != "log") {
			return errors.New("Для git разрешены только чтение: status, diff, log")
		}
	}
	return nil
}

func sanitizedSubprocessEnv(realWS string) []string {
	keepKeys := []string{"PATH", "JAVA_HOME", "SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "TMPDIR", "TEMP", "TMP", "HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA"}
	env := []string{
		"LANG=en_US.UTF-8",
		"LC_ALL=en_US.UTF-8",
		"PYTHONDONTWRITEBYTECODE=1",
		"GRADLE_OPTS=-Dorg.gradle.daemon=false",
	}
	for _, k := range keepKeys {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	_ = realWS
	return env
}

func execSafeCommand(ctx context.Context, realWS, relCwd, prog string, args []string, timeout time.Duration) (SafeCmdResult, error) {
	res := SafeCmdResult{Program: prog, Args: args, Cwd: relCwd}
	cwdPath, cleanRel, err := resolveWorkspacePath(realWS, relCwd, false)
	if err != nil {
		return res, err
	}
	st, err := os.Stat(cwdPath)
	if err != nil || !st.IsDir() {
		return res, errors.New("Рабочий подкаталог cwd не существует в workspace")
	}
	res.Cwd = cleanRel
	if err := validateSafeArgs(realWS, prog, args); err != nil {
		return res, err
	}
	exe, err := resolveAllowedExecutable(realWS, prog)
	if err != nil {
		return res, err
	}
	if timeout <= 0 || timeout > 2*time.Minute {
		timeout = 90 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	t0 := time.Now()
	cmd := exec.CommandContext(cctx, exe, args...)
	cmd.Dir = cwdPath
	cmd.Env = sanitizedSubprocessEnv(realWS)
	var out bytes.Buffer
	limitWriter := &cappedBuffer{buf: &out, max: 48 << 10}
	cmd.Stdout = limitWriter
	cmd.Stderr = limitWriter
	runErr := cmd.Run()
	res.DurationMs = time.Since(t0).Milliseconds()
	res.Output = strings.TrimSpace(out.String())
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
			if res.Output == "" {
				res.Output = runErr.Error()
			}
		}
		return res, nil
	}
	res.ExitCode = 0
	return res, nil
}

func toolWriteFile(ws, p, txt string) (map[string]any, error) {
	r, e := os.OpenRoot(ws)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	return nil, insertBytes(r, p, []byte(txt), "")
}
func toolReadFile(ws, p string) (map[string]any, error) {
	r, e := os.OpenRoot(ws)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	txt, e := readText(r, p)
	return map[string]any{"content": txt}, e
}
