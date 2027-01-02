package web_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Y4dd/jester/internal/web/demo"
)

//go:embed testdata/dashboard.js
var dashboardSteps string

// TestDashboard clicks through the dashboard in Chromium, at phone size. The steps are in testdata/dashboard.js.
func TestDashboard(t *testing.T) {
	var chromium string
	for _, name := range []string{"chromium", "google-chrome", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			chromium = path
			break
		}
	}
	if chromium == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no Chromium: the dashboard would go untested")
		}
		t.Skip("needs Chromium or Chrome")
	}
	c := setup(t).as(demo.Owner)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.SetCookie(w, c.cookie)
		}
		c.h.ServeHTTP(w, r)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// Not t.TempDir: the browser's helpers can still be writing here for a moment after it is gone.
	profile, err := os.MkdirTemp("", "jester-chromium-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for range 20 {
			time.Sleep(100 * time.Millisecond)
			if os.RemoveAll(profile) == nil {
				return
			}
		}
		t.Logf("%s is left behind", profile)
	}()
	// No sandbox, because CI machines may not allow one. It only opens the page served above, and can't reach the network.
	cmd := exec.CommandContext(ctx, chromium, "--headless=new", "--no-sandbox", "--no-first-run", "--disable-dev-shm-usage",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1", "--remote-debugging-port=0", "--user-data-dir="+profile, "about:blank")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()

	var port string
	for port == "" {
		if data, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort")); err == nil {
			port, _, _ = strings.Cut(string(data), "\n")
		}
		select {
		case <-ctx.Done():
			t.Fatal("Chromium didn't start")
		case <-time.After(50 * time.Millisecond):
		}
	}
	var tabs []struct {
		Type string `json:"type"`
		URL  string `json:"webSocketDebuggerUrl"`
	}
	res, err := http.Get("http://127.0.0.1:" + port + "/json")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if err := json.NewDecoder(res.Body).Decode(&tabs); err != nil {
		t.Fatal(err)
	}
	var conn *websocket.Conn
	for _, tab := range tabs {
		if tab.Type == "page" {
			if conn, _, err = websocket.DefaultDialer.DialContext(ctx, tab.URL, nil); err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			break
		}
	}
	if conn == nil {
		t.Fatalf("no page to control in %+v", tabs)
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetReadDeadline(deadline)

	type exception struct {
		Exception struct {
			Description string `json:"description"`
		} `json:"exception"`
	}
	id := 0
	// call runs a DevTools command. Scripts that fail on the page meanwhile fail the test.
	call := func(method string, params map[string]any) {
		t.Helper()
		id++
		if err := conn.WriteJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		for {
			var m struct {
				ID     int
				Method string
				Error  json.RawMessage
				Params struct{ ExceptionDetails exception }
				Result struct{ ExceptionDetails *exception }
			}
			if err := conn.ReadJSON(&m); err != nil {
				t.Fatalf("%s: %v", method, err)
			}
			if m.Method == "Runtime.exceptionThrown" {
				t.Errorf("script error: %s", m.Params.ExceptionDetails.Exception.Description)
			}
			if m.ID != id {
				continue
			}
			if m.Error != nil {
				t.Fatalf("%s: %s", method, m.Error)
			}
			if m.Result.ExceptionDetails != nil {
				t.Fatal(m.Result.ExceptionDetails.Exception.Description)
			}
			return
		}
	}
	call("Runtime.enable", nil)
	call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 360, "height": 740, "deviceScaleFactor": 1, "mobile": true})
	// The steps run on the page itself, so they start before it has loaded and wait for what they need.
	call("Page.enable", nil)
	call("Page.navigate", map[string]any{"url": srv.URL})
	call("Runtime.evaluate", map[string]any{"expression": dashboardSteps, "awaitPromise": true, "userGesture": true})
}
