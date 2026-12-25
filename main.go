package main

import (
	"context"
	"crypto/tls"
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
	platformAddr := flag.String("platform-addr", "", "optional separate remote portal listener")
	platformHost := flag.String("platform-host", "", "exact portal hostname or IP (no port)")
	platformCert := flag.String("platform-cert", "", "TLS certificate PEM")
	platformKey := flag.String("platform-key", "", "TLS private key PEM")
	dataDir := flag.String("data-dir", "", "custom data directory")
	_ = flag.Bool("autostart", false, "launched at system startup")
	flag.Parse()
	host, _, hostErr := net.SplitHostPort(*addr)
	if hostErr != nil || (host != "localhost" && (net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback())) {
		showFatal("本地管理员地址必须为回环地址，例如 127.0.0.1:18515")
		return
	}
	if *platformAddr != "" && (*platformHost == "" || strings.ContainsAny(*platformHost, "/ @\\?#") || strings.Contains(*platformHost, ":") && net.ParseIP(*platformHost) == nil) {
		showFatal("远程入口必须指定准确的 -platform-host（不含端口）")
		return
	}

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
		showFatal("初始化数据目录失败：" + RedactSecrets(err.Error()))
		return
	}
	startupLog("store initialized at " + store.DataDir())

	authToken, err := randomHexStrict(24)
	if err != nil {
		showFatal("安全随机数生成失败：" + err.Error())
		return
	}
	srv := NewServer(store, authToken)
	if !*serverMode {
		srv.revealFolder = desktopRevealFunc()
		srv.desktopMode = true
	}
	defer srv.Close()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		showFatal(fmt.Sprintf("监听本地端口 %s 失败：%v", *addr, err))
		return
	}

	defer ln.Close()
	var portalSrv *http.Server
	if *platformAddr != "" {
		ph, _, err := net.SplitHostPort(*platformAddr)
		if err != nil {
			showFatal("远程监听地址无效")
			return
		}
		localOnly := ph == "localhost" || (net.ParseIP(ph) != nil && net.ParseIP(ph).IsLoopback())
		var cfg *tls.Config
		if *platformCert != "" || *platformKey != "" || !localOnly {
			pair, err := tls.LoadX509KeyPair(*platformCert, *platformKey)
			if err != nil {
				showFatal("远程非回环入口必须配置有效 TLS 证书和私钥")
				return
			}
			cfg = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
		}
		pl, err := net.Listen("tcp", *platformAddr)
		if err != nil {
			showFatal("远程入口监听失败：" + err.Error())
			return
		}
		defer pl.Close()
		if cfg != nil {
			pl = tls.NewListener(pl, cfg)
		}
		portalSrv = &http.Server{Handler: srv.platform.Handler(*platformHost), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 150 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
		go func() {
			if err := portalSrv.Serve(pl); err != nil && err != http.ErrServerClosed {
				startupLog("portal server stopped")
			}
		}()
		scheme := "http"
		if cfg != nil {
			scheme = "https"
		}
		startupLog("platform portal listening " + scheme + "://" + pl.Addr().String())
		if *serverMode {
			log.Printf("Platform portal listening %s://%s", scheme, pl.Addr().String())
		}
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
			startupLog("http server error: " + RedactSecrets(err.Error()))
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
	if portalSrv != nil {
		_ = portalSrv.Shutdown(ctx)
		_ = portalSrv.Close()
	}
	_ = httpSrv.Shutdown(ctx)
	startupLog("CloudDeck exited cleanly")
}
