//go:build windows

package main

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

var (
	kernel32            = windows.NewLazySystemDLL("kernel32.dll")
	procCreateMutexW    = kernel32.NewProc("CreateMutexW")
	procCloseHandle     = kernel32.NewProc("CloseHandle")
	user32              = windows.NewLazySystemDLL("user32.dll")
	procMessageBoxW     = user32.NewProc("MessageBoxW")
	shell32             = windows.NewLazySystemDLL("shell32.dll")
	procShellExecW      = shell32.NewProc("ShellExecuteW")
	singleInstanceMutex uintptr
)

const (
	errorAlreadyExists = 183
	swRestore          = 9
	mainWindowTitle    = "CloudDeck · 云匣 — 全能网盘桌面端"
)

func perUserTempDir(sub string) string {
	user := os.Getenv("USERNAME")
	if user == "" {
		user = "user"
	}
	safeUser := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, user)
	dir := filepath.Join(os.TempDir(), "CloudDeck-"+safeUser, sub)
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

func redactURLForLog(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	u.User = nil
	if u.RawQuery != "" {
		u.RawQuery = "redacted"
	}
	return u.String()
}

func isSafeLocalHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return isAllowedLocalHost(u.Host)
}

func startupLogPath() string {
	if v := os.Getenv("LOCALAPPDATA"); v != "" {
		return filepath.Join(v, "CloudDeck", "startup.log")
	}
	return filepath.Join(perUserTempDir("logs"), "startup.log")
}

func startupLog(msg string) {
	p := startupLogPath()
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), msg)
}

func showNativeMessage(title, text string) {
	t, _ := windows.UTF16PtrFromString(title)
	m, _ := windows.UTF16PtrFromString(text)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x40)
}

func showFatal(msg string) {
	startupLog("FATAL: " + msg)
	showNativeMessage("CloudDeck · 云匣 — 启动错误", msg+"\n\n诊断日志："+startupLogPath())
}

func acquireSingleInstance() bool {
	name, err := windows.UTF16PtrFromString("Local\\CloudDeck_Desktop_SingleInstance_v12")
	if err != nil {
		return false
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		// Fail-Closed: do not silently allow duplicate instances on mutex failure
		return false
	}
	if errno, ok := callErr.(syscall.Errno); ok && errno == errorAlreadyExists {
		_, _, _ = procCloseHandle.Call(h)
		return false
	}
	singleInstanceMutex = h
	return true
}

func focusExistingInstance() bool {
	findWindow := user32.NewProc("FindWindowW")
	showWindow := user32.NewProc("ShowWindow")
	setForeground := user32.NewProc("SetForegroundWindow")
	isIconic := user32.NewProc("IsIconic")
	title, _ := windows.UTF16PtrFromString(mainWindowTitle)
	for i := 0; i < 12; i++ {
		hwnd, _, _ := findWindow.Call(0, uintptr(unsafe.Pointer(title)))
		if hwnd != 0 {
			if iconic, _, _ := isIconic.Call(hwnd); iconic != 0 {
				showWindow.Call(hwnd, swRestore)
			}
			setForeground.Call(hwnd)
			return true
		}
		time.Sleep(120 * time.Millisecond)
	}
	return false
}

func dirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".probe_*")
	if err != nil {
		return false
	}
	p := f.Name()
	f.Close()
	_ = os.Remove(p)
	return true
}

func webviewDataDir(store *Store) string {
	var candidates []string
	if v := os.Getenv("LOCALAPPDATA"); v != "" {
		candidates = append(candidates, filepath.Join(v, "CloudDeck", "WebView2"))
	}
	if v := os.Getenv("APPDATA"); v != "" {
		candidates = append(candidates, filepath.Join(v, "CloudDeck", "WebView2"))
	}
	candidates = append(candidates, filepath.Join(store.DataDir(), "WebView2"))
	candidates = append(candidates, perUserTempDir("WebView2"))
	for _, c := range candidates {
		if dirWritable(c) {
			return c
		}
		startupLog("WebView2 data dir not writable: " + c)
	}
	return perUserTempDir("WebView2")
}

func tryWebView(targetURL string, dataDir string) (opened bool) {
	defer func() {
		if r := recover(); r != nil {
			startupLog(fmt.Sprintf("WebView2 panic: %v", r))
			opened = false
		}
	}()
	startupLog("trying WebView2 with DataPath=" + dataDir)
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataDir,
		WindowOptions: webview2.WindowOptions{
			Title:  mainWindowTitle,
			Width:  1320,
			Height: 840,
			IconId: 1,
			Center: true,
		},
	})
	if w == nil {
		startupLog("WebView2 returned nil (runtime missing or init failed); trying browser app-window fallback")
		return false
	}
	defer w.Destroy()
	w.SetSize(1320, 840, webview2.HintNone)
	w.SetSize(960, 640, webview2.HintMin)
	w.Navigate(targetURL)
	startupLog("WebView2 window opened successfully")
	w.Run()
	startupLog("WebView2 window closed cleanly")
	return true
}

func browserAppCandidates() []struct {
	name string
	path string
} {
	var out []struct {
		name string
		path string
	}
	add := func(name, p string) {
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				out = append(out, struct{ name, path string }{name, p})
			}
		}
	}
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		if v := os.Getenv(env); v != "" {
			add("Edge", filepath.Join(v, "Microsoft", "Edge", "Application", "msedge.exe"))
		}
	}
	if p, err := exec.LookPath("msedge.exe"); err == nil {
		add("Edge", p)
	}
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		if v := os.Getenv(env); v != "" {
			add("Chrome", filepath.Join(v, "Google", "Chrome", "Application", "chrome.exe"))
		}
	}
	if p, err := exec.LookPath("chrome.exe"); err == nil {
		add("Chrome", p)
	}
	return out
}

func runDesktopUI(targetURL string, store *Store) {
	if !isSafeLocalHTTPURL(targetURL) {
		showFatal("拒绝打开非本地 HTTP 地址：" + redactURLForLog(targetURL))
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Level 1: Native WebView2 window
	if tryWebView(targetURL, webviewDataDir(store)) {
		return
	}

	// Level 2 & 3: Standalone Edge or Chrome App Window (--app=url with isolated profile)
	profile := filepath.Join(store.DataDir(), "BrowserAppProfile")
	_ = os.MkdirAll(profile, 0o700)
	for _, b := range browserAppCandidates() {
		startupLog("trying fallback " + b.name + ": " + b.path)
		cmd := exec.Command(b.path,
			"--app="+targetURL,
			"--user-data-dir="+profile,
			"--no-first-run",
			"--no-default-browser-check",
			"--window-size=1320,840",
		)
		start := time.Now()
		if err := cmd.Run(); err == nil {
			if time.Since(start) > 2*time.Second {
				startupLog(b.name + " app window closed by user")
				return
			}
			startupLog(b.name + " exited too quickly; trying next fallback")
		} else {
			startupLog(b.name + " launch error: " + RedactSecrets(err.Error()))
		}
	}

	// Level 4: System default browser via ShellExecuteW (scheme & localhost verified above)
	startupLog("opening system default browser via ShellExecuteW: " + redactURLForLog(targetURL))
	verb, _ := windows.UTF16PtrFromString("open")
	target, _ := windows.UTF16PtrFromString(targetURL)
	r, _, _ := procShellExecW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
	if r <= 32 {
		showFatal(fmt.Sprintf("无法自动打开窗口 (ShellExecute=%d)。\n请手动在浏览器中打开：%s", r, redactURLForLog(targetURL)))
		return
	}
	// Keep local server alive for up to 12 hours while user interacts in default browser
	time.Sleep(12 * time.Hour)
}
