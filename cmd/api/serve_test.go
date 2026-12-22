package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
)

// hangLimit only bounds a broken run; a passing test never waits for it.
const hangLimit = 5 * time.Second

// runningServer is serve on a free port with one request held inside its handler.
type runningServer struct {
	addr     string
	release  chan struct{} // close to let the request finish
	finished chan struct{} // closed when the handler returns
	stopping chan struct{} // closed when the server begins to shut down
	status   chan int      // status of the held request, 0 if it got no response
	claims   chan struct{} // closed by stopClaims
	worker   chan bool     // on worker close: had the handler returned?
	result   chan error    // what serve returned
	log      *bytes.Buffer // read only after result
	quit     chan<- os.Signal
}

func startWithRequestInFlight(t *testing.T, drainTTL time.Duration) *runningServer {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	quit := make(chan os.Signal, 1)
	s := &runningServer{
		addr:     listener.Addr().String(),
		release:  make(chan struct{}),
		finished: make(chan struct{}),
		stopping: make(chan struct{}),
		status:   make(chan int, 1),
		claims:   make(chan struct{}),
		worker:   make(chan bool, 1),
		result:   make(chan error, 1),
		log:      &bytes.Buffer{},
		quit:     quit,
	}

	started := make(chan struct{})
	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	e.Listener = listener
	e.GET("/slow", func(c echo.Context) error {
		defer close(s.finished)
		close(started)
		<-s.release
		return c.NoContent(http.StatusOK)
	})

	server := &http.Server{ReadHeaderTimeout: hangLimit}
	server.RegisterOnShutdown(func() { close(s.stopping) })
	t.Cleanup(func() {
		select {
		case <-s.release:
		default:
			close(s.release)
		}
		_ = server.Close()
		_ = listener.Close()
	})

	logger := slog.New(slog.NewJSONHandler(s.log, nil))
	go func() {
		s.result <- serve(logger, e, server, quit, drainTTL,
			func() { close(s.claims) },
			func(context.Context) error {
				select {
				case <-s.finished:
					s.worker <- true
				default:
					s.worker <- false
				}
				return nil
			})
	}()

	go func() {
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: hangLimit}
		resp, err := client.Get("http://" + s.addr + "/slow")
		if err != nil {
			s.status <- 0
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		s.status <- resp.StatusCode
	}()
	receive(t, started, "request to reach the handler")

	return s
}

func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(hangLimit):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

func TestServe_waitsForRunningRequest(t *testing.T) {
	s := startWithRequestInFlight(t, hangLimit)

	s.quit <- syscall.SIGTERM

	select {
	case <-s.stopping:
	case err := <-s.result:
		t.Fatalf("serve returned %v with a request still running and the server not shut down", err)
	case <-time.After(hangLimit):
		t.Fatal("server did not begin to shut down")
	}
	receive(t, s.claims, "claims to stop")
	if conn, err := net.DialTimeout("tcp", s.addr, hangLimit); err == nil {
		_ = conn.Close()
		t.Error("new connection accepted during shutdown")
	}

	close(s.release)

	if status := receive(t, s.status, "the response"); status != http.StatusOK {
		t.Errorf("request in flight got status %d, want %d", status, http.StatusOK)
	}
	if err := receive(t, s.result, "serve to return"); err != nil {
		t.Errorf("serve = %v, want nil", err)
	}
	if afterRequest := receive(t, s.worker, "worker close"); !afterRequest {
		t.Error("worker closed while a request was still running")
	}
	if strings.Contains(s.log.String(), `"level":"ERROR"`) {
		t.Errorf("clean shutdown logged an error: %s", s.log)
	}
}

func TestServe_requestOutlivesDrain(t *testing.T) {
	s := startWithRequestInFlight(t, 50*time.Millisecond)

	s.quit <- syscall.SIGTERM

	if err := receive(t, s.result, "serve to return"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("serve = %v, want %v", err, context.DeadlineExceeded)
	}
	receive(t, s.worker, "worker close")
}
