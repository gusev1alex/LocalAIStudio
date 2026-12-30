// Local AI Studio. Win32 host with Edge app mode or system browser fallback.
#define UNICODE
#define _UNICODE
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <shellapi.h>
#include <shlwapi.h>
#include <stdio.h>
#include <stdlib.h>
#include <wchar.h>

#pragma comment(lib, "user32.lib")
#pragma comment(lib, "gdi32.lib")
#pragma comment(lib, "shell32.lib")
#pragma comment(lib, "advapi32.lib")

static HANDLE g_job = NULL;
static PROCESS_INFORMATION g_backend = {0};
static PROCESS_INFORMATION g_webview = {0};
static wchar_t g_url[1024] = {0};

static void show_fatal(const wchar_t *msg) {
    MessageBoxW(NULL, msg, L"Local AI Studio", MB_OK | MB_ICONERROR);
}

static int find_edge_webview_host(wchar_t *out, size_t cap) {
    const wchar_t *roots[] = {
        L"C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
        L"C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe",
    };
    for (size_t i = 0; i < sizeof(roots) / sizeof(roots[0]); i++) {
        DWORD attr = GetFileAttributesW(roots[i]);
        if (attr != INVALID_FILE_ATTRIBUTES && !(attr & FILE_ATTRIBUTE_DIRECTORY)) {
            wcsncpy(out, roots[i], cap - 1);
            out[cap - 1] = 0;
            return 1;
        }
    }
    wchar_t localApp[MAX_PATH] = {0};
    if (GetEnvironmentVariableW(L"LOCALAPPDATA", localApp, MAX_PATH) > 0) {
        _snwprintf(out, cap - 1, L"%s\\Microsoft\\Edge\\Application\\msedge.exe", localApp);
        DWORD attr = GetFileAttributesW(out);
        if (attr != INVALID_FILE_ATTRIBUTES && !(attr & FILE_ATTRIBUTE_DIRECTORY)) {
            return 1;
        }
    }
    return 0;
}

static int start_backend_process(const wchar_t *exeDir, const wchar_t *dataDir) {
    wchar_t backendExe[MAX_PATH] = {0};
    wchar_t workerPy[MAX_PATH] = {0};
    _snwprintf(backendExe, MAX_PATH - 1, L"%s\\Resources\\localai-backend.exe", exeDir);
    _snwprintf(workerPy, MAX_PATH - 1, L"%s\\Resources\\worker.py", exeDir);

    if (GetFileAttributesW(backendExe) == INVALID_FILE_ATTRIBUTES) {
        show_fatal(L"Resources\\localai-backend.exe not found in application bundle.");
        return 0;
    }

    SECURITY_ATTRIBUTES sa = {0};
    sa.nLength = sizeof(sa);
    sa.bInheritHandle = TRUE;
    HANDLE hRead = NULL, hWrite = NULL;
    if (!CreatePipe(&hRead, &hWrite, &sa, 0)) {
        show_fatal(L"Failed to create local stdio pipe.");
        return 0;
    }
    SetHandleInformation(hRead, HANDLE_FLAG_INHERIT, 0);

    wchar_t logPath[MAX_PATH] = {0};
    _snwprintf(logPath, MAX_PATH - 1, L"%s\\backend.log", dataDir);
    HANDLE hLog = CreateFileW(logPath, GENERIC_WRITE, FILE_SHARE_READ, &sa, CREATE_ALWAYS, FILE_ATTRIBUTE_NORMAL, NULL);

    STARTUPINFOW si = {0};
    si.cb = sizeof(si);
    si.dwFlags = STARTF_USESTDHANDLES | STARTF_USESHOWWINDOW;
    si.wShowWindow = SW_HIDE;
    si.hStdOutput = hWrite;
    si.hStdError = (hLog != INVALID_HANDLE_VALUE) ? hLog : hWrite;
    si.hStdInput = GetStdHandle(STD_INPUT_HANDLE);

    wchar_t cmdLine[2048] = {0};
    _snwprintf(cmdLine, 2047, L"\"%s\" --data \"%s\" --worker \"%s\" --owner-pid %lu",
               backendExe, dataDir, workerPy, (unsigned long)GetCurrentProcessId());

    BOOL ok = CreateProcessW(backendExe, cmdLine, NULL, NULL, TRUE, CREATE_NO_WINDOW, NULL, exeDir, &si, &g_backend);
    CloseHandle(hWrite);
    if (hLog != INVALID_HANDLE_VALUE) CloseHandle(hLog);
    if (!ok) {
        CloseHandle(hRead);
        show_fatal(L"Could not start localai-backend.exe.");
        return 0;
    }
    if (g_job) AssignProcessToJobObject(g_job, g_backend.hProcess);

    char line[1024] = {0};
    DWORD pos = 0, got = 0;
    while (pos < sizeof(line) - 1 && ReadFile(hRead, &line[pos], 1, &got, NULL) && got == 1) {
        if (line[pos] == '\n' || line[pos] == '\r') {
            if (pos > 0) break;
            continue;
        }
        pos++;
    }
    line[pos] = 0;
    CloseHandle(hRead);

    if (strncmp(line, "http://127.0.0.1:", 17) != 0) {
        show_fatal(L"Go backend did not emit loopback session URL. Inspect %LOCALAPPDATA%\\Local AI Studio\\backend.log.");
        return 0;
    }
    MultiByteToWideChar(CP_UTF8, 0, line, -1, g_url, 1023);
    return 1;
}

static LRESULT CALLBACK HostWndProc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    switch (msg) {
    case WM_DESTROY:
        PostQuitMessage(0);
        return 0;
    }
    return DefWindowProcW(hwnd, msg, wp, lp);
}

int WINAPI WinMain(HINSTANCE hInst, HINSTANCE hPrev, LPSTR lpCmd, int nShow) {
    (void)hPrev; (void)lpCmd; (void)nShow;

    g_job = CreateJobObjectW(NULL, NULL);
    if (g_job) {
        JOBOBJECT_EXTENDED_LIMIT_INFORMATION jeli = {0};
        jeli.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | JOB_OBJECT_LIMIT_BREAKAWAY_OK; // Only the explicit update helper requests breakaway
        SetInformationJobObject(g_job, JobObjectExtendedLimitInformation, &jeli, sizeof(jeli));
    }

    wchar_t exePath[MAX_PATH] = {0};
    GetModuleFileNameW(NULL, exePath, MAX_PATH - 1);
    wchar_t *slash = wcsrchr(exePath, L'\\');
    if (slash) *slash = 0;

    wchar_t localApp[MAX_PATH] = {0};
    if (GetEnvironmentVariableW(L"LOCALAPPDATA", localApp, MAX_PATH - 1) == 0) {
        GetTempPathW(MAX_PATH - 1, localApp);
    }
    wchar_t dataDir[MAX_PATH] = {0};
    _snwprintf(dataDir, MAX_PATH - 1, L"%s\\Local AI Studio", localApp);
    CreateDirectoryW(dataDir, NULL);

    if (!start_backend_process(exePath, dataDir)) {
        if (g_job) CloseHandle(g_job);
        return 1;
    }

    wchar_t edgeExe[MAX_PATH] = {0};
    if (find_edge_webview_host(edgeExe, MAX_PATH)) {
        wchar_t profileDir[MAX_PATH] = {0};
        _snwprintf(profileDir, MAX_PATH - 1, L"%s\\webview-session", dataDir);
        CreateDirectoryW(profileDir, NULL);

        wchar_t uiCmd[2048] = {0};
        _snwprintf(uiCmd, 2047,
                   L"\"%s\" --app=\"%s\" --user-data-dir=\"%s\" --window-size=1160,780 --no-first-run --no-default-browser-check --disable-features=Translate",
                   edgeExe, g_url, profileDir);
        STARTUPINFOW si = {0};
        si.cb = sizeof(si);
        if (CreateProcessW(edgeExe, uiCmd, NULL, NULL, FALSE, 0, NULL, exePath, &si, &g_webview)) {
            if (g_job) AssignProcessToJobObject(g_job, g_webview.hProcess);
            HANDLE handles[2] = {g_webview.hProcess, g_backend.hProcess};
            WaitForMultipleObjects(2, handles, FALSE, INFINITE);
            TerminateProcess(g_webview.hProcess, 0);
            TerminateProcess(g_backend.hProcess, 0);
            CloseHandle(g_webview.hThread);
            CloseHandle(g_webview.hProcess);
            CloseHandle(g_backend.hThread);
            CloseHandle(g_backend.hProcess);
            if (g_job) CloseHandle(g_job);
            return 0;
        }
    }

    // Fallback: open default system browser and keep a compact native Win32 controller window alive
    ShellExecuteW(NULL, L"open", g_url, NULL, NULL, SW_SHOWNORMAL);
    WNDCLASSW wc = {0};
    wc.lpfnWndProc = HostWndProc;
    wc.hInstance = hInst;
    wc.hIcon = LoadIconW(hInst, MAKEINTRESOURCEW(1));
    wc.lpszClassName = L"LocalAIStudioHost";
    wc.hbrBackground = CreateSolidBrush(RGB(42, 41, 48));
    RegisterClassW(&wc);
    HWND hwnd = CreateWindowExW(0, wc.lpszClassName, L"Local AI Studio 0.5.3 (Close to stop local backend)",
                                WS_OVERLAPPED | WS_CAPTION | WS_SYSMENU | WS_MINIMIZEBOX,
                                CW_USEDEFAULT, CW_USEDEFAULT, 460, 140, NULL, NULL, hInst, NULL);
    ShowWindow(hwnd, SW_SHOWNORMAL);
    MSG msg;
    while (GetMessageW(&msg, NULL, 0, 0) > 0) {
        TranslateMessage(&msg);
        DispatchMessageW(&msg);
    }
    if (g_backend.hProcess) TerminateProcess(g_backend.hProcess, 0);
    if (g_job) CloseHandle(g_job);
    return 0;
}
