package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"
)

// TestServeUntilSignalWaitsForInflight 验证收到停止信号后，
// 服务会等待在途请求处理完成再退出，而不是直接断开连接。
func TestServeUntilSignalWaitsForInflight(t *testing.T) {
	started := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- serveUntilSignal(ctx, server, listener, log)
	}()

	address := listener.Addr().String()
	waitForListener(t, address)

	type result struct {
		status int
		err    error
	}
	requestDone := make(chan result, 1)
	go func() {
		response, err := http.Get("http://" + address + "/slow")
		if err != nil {
			requestDone <- result{err: err}
			return
		}
		defer response.Body.Close()
		requestDone <- result{status: response.StatusCode}
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("请求未到达处理器")
	}

	cancel()

	select {
	case outcome := <-requestDone:
		if outcome.err != nil {
			t.Fatalf("在途请求被中断: %v", outcome.err)
		}
		if outcome.status != http.StatusOK {
			t.Fatalf("在途请求状态码异常: %d", outcome.status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("在途请求未在停机窗口内完成")
	}

	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("停机返回错误: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("服务未在预期时间内退出")
	}
}

func waitForListener(t *testing.T, address string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		connection, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err == nil {
			connection.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("服务未在预期时间内开始监听")
}
