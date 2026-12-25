package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	defer func() {
		if r := recover(); r != nil {
			showFatal(fmt.Sprintf("程序发生未预期的崩溃：%v", r))
		}
	}()

	serverMode := flag.Bool("server", false, "run in headless HTTP server mode")
	addr := flag.String("addr", "127.0.0.1:0", "listen address (e.g. 127.0.0.1:18515)")
	dataDir := flag.String("data-dir", "", "custom data directory")
	_ = flag.Bool("autostart", false, "launched at system startup")
	flag.Parse()

	startupLog(fmt.Sprintf("CloudDeck v%s starting (serverMode=%v)", AppVersion, *serverMode))

	if !*serverMode {
		if !acquireSingleInstance() {
			startupLog("another instance detected; attempting to focus existing window")
			if focusExistingInstance() {
				startupLog("focused existing window; exiting duplicate launch")
				return
			}
			startupLog("existing instance had no visible window; continuing launch")
		}
	}

	store, err := NewStore(*dataDir)
	if err != nil {
		showFatal("初始化数据目录失败：" + err.Error())
		return
	}
	startupLog("store initialized at " + store.DataDir())

	authToken, err := randomHexStrict(24)
	if err != nil {
		showFatal("安全随机数生成失败：" + err.Error())
		return
	}
	srv := NewServer(store, authToken)
	defer srv.Close()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		showFatal(fmt.Sprintf("监听本地端口 %s 失败：%v", *addr, err))
		return
	}

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	boundURL := fmt.Sprintf("http://%s/", ln.Addr().String())
	srv.SetBaseURL(strings.TrimRight(boundURL, "/"))
	startupLog("HTTP server bound at " + boundURL)

	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			startupLog("http server error: " + err.Error())
		}
	}()

	if *serverMode {
		log.Printf("CloudDeck v%s listening on %s", AppVersion, boundURL)
		sigC := make(chan os.Signal, 1)
		signal.Notify(sigC, syscall.SIGINT, syscall.SIGTERM)
		<-sigC
	} else {
		runDesktopUI(boundURL, store)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	startupLog("CloudDeck exited cleanly")
}
