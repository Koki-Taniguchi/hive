package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/mcpauth"
	"github.com/Koki-Taniguchi/hive/internal/infra/upstream"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

// The only browser interaction is an explicit login. A headless invocation
// can finish by pasting the redirect URI, without binding a local port.
type loginFlow struct {
	in     io.Reader
	out    io.Writer
	listen func(string, string) (net.Listener, error)
	open   func(context.Context, string) error
}

func openAuthorization(ctx context.Context, address string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	return exec.CommandContext(ctx, name, address).Run()
}

func (f loginFlow) run(ctx context.Context, store upstream.Settings, q mcpOptions) error {
	var lookup mcpconfig.Lookup = os.LookupEnv
	if q.op == "logout" {
		lookup = nil
	}
	account, err := store.Account(q.scope, q.name, lookup)
	if err != nil {
		return err
	}
	if q.op == "logout" {
		return account.Logout(ctx)
	}
	return f.authorize(ctx, q, account.Login)
}

func (f loginFlow) authorize(ctx context.Context, q mcpOptions, login func(context.Context, string, mcpauth.Consent) error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	listen := "127.0.0.1:" + strconv.Itoa(q.port)
	var listener net.Listener
	if !q.headless {
		var err error
		listener, err = f.listen("tcp4", listen)
		if err != nil {
			return errors.New("cannot open local port for login; use --no-browser instead")
		}
		defer listener.Close()
		listen = listener.Addr().String()
	} else if q.port == 0 {
		var seed [2]byte
		rand.Read(seed[:])
		listen = "127.0.0.1:" + strconv.Itoa(49152+int(binary.BigEndian.Uint16(seed[:])%16384))
	}
	redirect := "http://" + listen + "/callback"
	return login(ctx, redirect, func(ctx context.Context, a mcpauth.Authorization) (string, error) {
		fmt.Fprintln(f.out, "Authorization server:", terminal.Safe(a.Issuer))
		fmt.Fprintln(f.out, "Token endpoint:", terminal.Safe(a.TokenEndpoint))
		if q.headless {
			fmt.Fprintln(f.out, "Open the following URL in your browser:")
			fmt.Fprintln(f.out, terminal.Safe(a.URL))
			fmt.Fprintln(f.out, "Paste the full redirect URL shown after authorization:")
			return readCallback(ctx, f.in)
		}
		if err := f.open(ctx, a.URL); err != nil {
			return "", errors.New("cannot launch browser; use --no-browser instead")
		}
		return waitCallback(ctx, listener, a)
	})
}

func readCallback(ctx context.Context, in io.Reader) (string, error) {
	result := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(io.LimitReader(in, 16386))
		s.Buffer(make([]byte, 4096), 16385)
		if s.Scan() {
			result <- strings.TrimSpace(s.Text())
			return
		}
		result <- ""
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case raw := <-result:
		if raw == "" {
			return "", mcpauth.ErrCallback
		}
		return raw, nil
	}
}

func callbackHandler(a mcpauth.Authorization, accepted chan<- string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		raw := "http://" + r.Host + r.URL.RequestURI()
		if r.Method != http.MethodGet || !a.Matches(raw) {
			http.Error(w, "Invalid callback", http.StatusBadRequest)
			return
		}
		select {
		case accepted <- raw:
			fmt.Fprintln(w, "Return to hive to check the login result.")
		default:
			http.Error(w, "Already received", http.StatusConflict)
		}
	})
}

func waitCallback(ctx context.Context, l net.Listener, a mcpauth.Authorization) (string, error) {
	accepted := make(chan string, 1)
	srv := http.Server{Handler: callbackHandler(a, accepted), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10}
	defer srv.Close()
	ended := make(chan error, 1)
	go func() { ended <- srv.Serve(l) }()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-ended:
		return "", errors.New("login callback listener closed")
	case result := <-accepted:
		drain, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_ = srv.Shutdown(drain)
		return result, nil
	}
}
