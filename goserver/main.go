package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

func main() {
	port := flag.Int("port", 8443, "监听端口")
	host := flag.String("host", "0.0.0.0", "监听地址")
	speaker := flag.String("speaker", "", "指定抓取的输出设备名称或关键字")
	virtual := flag.String("virtual", "", "指定虚拟声卡播放端名称")
	noVirtual := flag.Bool("no-virtual", false, "禁用虚拟声卡自动检测")
	noRecord := flag.Bool("no-record", false, "不把手机麦克风录成文件")
	noDenoise := flag.Bool("no-denoise", false, "关闭电脑端人声降噪")
	denoiseStrength := flag.Float64("denoise-strength", 0.75, "降噪强度 0..1")
	noAGC := flag.Bool("no-agc", false, "关闭麦克风后置自动增益与软限幅")
	codecMode := flag.String("codec", codecModeAuto, "音频编码：auto（支持时用 Opus）或 pcm")
	opusLossRate := flag.Int("opus-loss-rate", 0, "扬声器 Opus CELT 预期丢包率（0-100%，0 为关闭）")
	listDevices := flag.Bool("list-devices", false, "列出可用音频设备")
	tokenFlag := flag.String("token", "", "固定配对令牌")
	dataDirFlag := flag.String("data-dir", "", "数据目录（certs/recordings）")
	advertiseIPFlag := flag.String("advertise-ip", "", "对外公布的 IPv4（例如 USB 网络共享地址）")
	flag.Parse()

	log.SetFlags(log.Ltime)
	if *listDevices {
		listAudioDevices()
		return
	}
	if *port < 1 || *port > 65535 {
		log.Fatalf("无效端口：%d", *port)
	}
	codecModeValue := strings.ToLower(strings.TrimSpace(*codecMode))
	if codecModeValue != codecModeAuto && codecModeValue != codecModePCM {
		log.Fatalf("不支持的音频编码：%s", *codecMode)
	}
	*codecMode = normalizeCodecMode(codecModeValue)
	if *opusLossRate < 0 || *opusLossRate > 100 {
		log.Fatalf("--opus-loss-rate 必须在 0-100 之间：%d", *opusLossRate)
	}
	advertiseIP := strings.TrimSpace(*advertiseIPFlag)
	if advertiseIP != "" {
		ip4 := net.ParseIP(advertiseIP).To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsUnspecified() {
			log.Fatalf("无效的对外地址：%s", *advertiseIPFlag)
		}
		advertiseIP = ip4.String()
	}

	dataDir := resolveDataDir(*dataDirFlag)
	certsDir := filepath.Join(dataDir, "certs")
	recordDir := filepath.Join(dataDir, "recordings")
	addresses := networkAddresses(advertiseIP)
	ip := addresses[0].IP
	certMgr, err := newCertManager(certsDir, ip)
	if err != nil {
		log.Fatalf("准备 HTTPS 证书失败：%v", err)
	}
	token, err := loadOrCreateToken(filepath.Join(certsDir, "token"), *tokenFlag)
	if err != nil {
		log.Printf("无法保存令牌：%v（本次仍可使用）", err)
	}

	virtualName := ""
	if !*noVirtual {
		if strings.TrimSpace(*virtual) != "" {
			virtualName = strings.TrimSpace(*virtual)
		} else {
			virtualName = findVirtualSpeakerName()
		}
	}
	var denoiser *Denoiser
	if !*noDenoise {
		denoiser = NewDenoiser(*denoiseStrength)
	}
	bridge := NewBridgeWithCodec(token, recordDir, !*noRecord, *speaker, virtualName, denoiser, *codecMode)
	bridge.advertiseIP = advertiseIP
	bridge.opusLossRate = *opusLossRate
	if !*noAGC {
		bridge.agc = NewMicAGC()
	}
	mux := newMux(bridge, *port, advertiseIP, certMgr)

	tlsConfig := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"http/1.1"},
		GetCertificate: certMgr.GetCertificate,
	}
	server := &http.Server{
		Addr:              net.JoinHostPort(*host, strconv.Itoa(*port)),
		Handler:           mux,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	shareURL := ""
	virtualLabel := virtualName
	if virtualLabel == "" {
		virtualLabel = "未检测到 → 手机麦克风只录音"
	}
	denoiseLabel := "已关闭"
	if denoiser != nil {
		denoiseLabel = fmt.Sprintf("开启（强度 %.2f）", denoiser.Strength())
	}

	fmt.Println(strings.Repeat("=", 62))
	fmt.Println("  音频桥 · 手机当电脑的扬声器和麦克风（Go 版）")
	fmt.Println(strings.Repeat("=", 62))
	fmt.Printf("  电脑浏览器打开二维码页并用手机扫码：\n    https://localhost:%d/setup\n\n", *port)
	fmt.Println("  可用连接地址（USB 网络共享优先；也可在 /setup 页面切换）：")
	for _, addr := range addresses {
		u := fmt.Sprintf("https://%s/?token=%s", net.JoinHostPort(addr.IP, strconv.Itoa(*port)), url.QueryEscape(token))
		if shareURL == "" {
			shareURL = u
		}
		mark := ""
		if addr.Preferred {
			mark = "  [推荐]"
		}
		fmt.Printf("    [%s] %s%s\n", networkKindLabel(addr.Kind), u, mark)
	}
	fmt.Println()
	fmt.Printf("  本机测试：https://localhost:%d/?token=%s\n", *port, token)
	fmt.Printf("  Party Mode（电脑控制端）：https://localhost:%d/party?token=%s\n", *port, token)
	fmt.Printf("  令牌：%s\n", token)
	fmt.Printf("  数据目录：%s\n", dataDir)
	fmt.Printf("  虚拟声卡：%s\n", virtualLabel)
	recordLabel := recordDir
	if *noRecord {
		recordLabel = "已关闭"
	}
	fmt.Printf("  录音目录：%s\n", recordLabel)
	fmt.Printf("  人声降噪：%s\n", denoiseLabel)
	codecLabel := "PCM（自动协商已关闭）"
	if *codecMode == codecModeAuto {
		codecLabel = "PCM / Opus（手机支持时自动协商）"
	}
	fmt.Printf("  音频编码：%s\n", codecLabel)
	fmt.Println("  首次访问提示证书不受信任，点『高级 → 继续前往』。")
	fmt.Println("  按 Ctrl+C 停止。")
	fmt.Println(strings.Repeat("=", 62))
	if qr, err := qrcode.New(shareURL, qrcode.Low); err == nil {
		fmt.Print(qr.ToString(false))
	}

	certCtx, stopCertWatch := context.WithCancel(context.Background())
	defer stopCertWatch()
	go certMgr.watch(certCtx, 5*time.Second)

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.ListenAndServeTLS("", "")
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("HTTPS 服务异常退出：%v", err)
			bridge.Shutdown()
			os.Exit(1)
		}
	case <-sigCh:
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		bridge.Shutdown()
	}
}

func resolveDataDir(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		if !strings.HasPrefix(strings.ToLower(dir), strings.ToLower(os.TempDir())) {
			return dir
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return cwd
}
