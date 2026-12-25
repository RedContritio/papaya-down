package httpapi

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/redcontritio/papaya-down/internal/app"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/platform"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

const testIndexHTML = "<!doctype html><title>Test home</title>"

func newTestServer(t *testing.T, token, basePath string) (*Server, *task.Manager) {
	t.Helper()
	dir := t.TempDir()
	sites, err := profile.NewStore(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	tasks := task.New(func() int { return 1 })
	a := app.New(app.Options{StateDir: dir, Sites: sites, Tasks: tasks, TokenSet: token != ""})
	return New(Options{
		App:      a,
		Token:    token,
		BasePath: basePath,
		Web:      fstest.MapFS{"index.html": {Data: []byte(testIndexHTML)}},
	}), tasks
}

func serveRequest(t *testing.T, handler http.Handler, req *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s: status = %d, want %d, body = %s", req.Method, req.URL, w.Code, status, w.Body)
	}
	return w
}

func decodeResponse(t *testing.T, w *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
}

func writeFixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func jsonPathRequest(t *testing.T, endpoint, path string) *http.Request {
	t.Helper()
	data, err := json.Marshal(map[string]string{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestHandlerDualChannelAuth(t *testing.T) {
	const token = "test-token"
	const endpoint = "/api/v1/bootstrap"
	srv, _ := newTestServer(t, token, "")
	gateway, lan := srv.Handler(false), srv.Handler(true)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bootstrapRequest := func(target string) *http.Request {
		return httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	}
	checkBootstrap := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		var view app.BootstrapView
		decodeResponse(t, w, &view)
		if !view.TokenSet || view.Settings == nil || view.Version == "" {
			t.Fatalf("unexpected bootstrap response: %s", w.Body)
		}
	}
	checkBootstrap(t, serveRequest(t, gateway, bootstrapRequest(endpoint), http.StatusOK))

	home := serveRequest(t, lan, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusOK)
	if home.Body.String() != testIndexHTML {
		t.Fatalf("home body = %q, want %q", home.Body.String(), testIndexHTML)
	}
	checkHealth(t, lan, "/healthz")

	unauthorized := serveRequest(t, lan, bootstrapRequest(endpoint), http.StatusUnauthorized)
	var body errorBody
	decodeResponse(t, unauthorized, &body)
	if body.Error.Code != "auth" {
		t.Fatalf("error.code = %q, want auth", body.Error.Code)
	}

	t.Run("query token and cookie", func(t *testing.T) {
		w := serveRequest(t, lan, bootstrapRequest(endpoint+"?token="+token), http.StatusOK)
		checkBootstrap(t, w)

		var authCookie *http.Cookie
		for _, cookie := range w.Result().Cookies() {
			if cookie.Name == "papaya_down_token" {
				authCookie = cookie
				break
			}
		}
		if authCookie == nil || authCookie.Value == "" || authCookie.Value == token || authCookie.Path != "/" || !authCookie.HttpOnly {
			t.Fatalf("unexpected auth cookie (must be derived HMAC, not raw token): %v", authCookie)
		}
		req := bootstrapRequest(endpoint)
		req.AddCookie(authCookie)
		checkBootstrap(t, serveRequest(t, lan, req, http.StatusOK))
	})
	t.Run("login endpoint", func(t *testing.T) {
		bad := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader([]byte(`{"token":"wrong"}`)))
		bad.Header.Set("Content-Type", "application/json")
		serveRequest(t, lan, bad, http.StatusUnauthorized)

		good := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader([]byte(`{"token":"`+token+`"}`)))
		good.Header.Set("Content-Type", "application/json")
		w := serveRequest(t, lan, good, http.StatusOK)
		var authCookie *http.Cookie
		for _, cookie := range w.Result().Cookies() {
			if cookie.Name == "papaya_down_token" {
				authCookie = cookie
				break
			}
		}
		if authCookie == nil || authCookie.Value == token {
			t.Fatalf("expected derived session cookie from login, got %v", authCookie)
		}
		req := bootstrapRequest(endpoint)
		req.AddCookie(authCookie)
		checkBootstrap(t, serveRequest(t, lan, req, http.StatusOK))
	})
	for _, tc := range []struct{ name, header, value string }{
		{"bearer token", "Authorization", "Bearer " + token},
		{"custom header", "X-Papaya-Down-Token", token},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := bootstrapRequest(endpoint)
			req.Header.Set(tc.header, tc.value)
			checkBootstrap(t, serveRequest(t, lan, req, http.StatusOK))
		})
	}
}

func checkHealth(t *testing.T, handler http.Handler, path string) {
	t.Helper()
	w := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, path, nil), http.StatusOK)
	var view app.HealthView
	decodeResponse(t, w, &view)
	if !view.OK || view.Version == "" {
		t.Fatalf("unexpected health response: %+v", view)
	}
}

func TestHandlerBasePath(t *testing.T) {
	const base = "/app/papaya-down"
	srv, _ := newTestServer(t, "test-token", base)
	gateway, lan := srv.Handler(false), srv.Handler(true)
	w := serveRequest(t, gateway, httptest.NewRequest(http.MethodGet, base, nil), http.StatusMovedPermanently)
	if location := w.Header().Get("Location"); location != base+"/" {
		t.Fatalf("Location = %q, want %q", location, base+"/")
	}
	checkHealth(t, gateway, base+"/healthz")
	checkHealth(t, lan, "/healthz")
}

func TestHandlerSitesImport(t *testing.T) {
	const endpoint = "/api/v1/sites/import"
	siteYAML := func(id string) string {
		return fmt.Sprintf("id: %s\nname: Test Site\ngroup: fixtures\nsearch:\n  strategy: none\nresolve:\n  strategy: page\n", id)
	}
	for _, tc := range []struct {
		name string
		req  func(*testing.T, string) *http.Request
	}{
		{"multipart", func(t *testing.T, id string) *http.Request {
			var data bytes.Buffer
			form := multipart.NewWriter(&data)
			part, err := form.CreateFormFile("file", "upload.yaml")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(part, siteYAML(id)); err != nil {
				t.Fatal(err)
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, endpoint, &data)
			req.Header.Set("Content-Type", form.FormDataContentType())
			return req
		}},
		{"json", func(t *testing.T, id string) *http.Request {
			path := filepath.Join(t.TempDir(), "import.yaml")
			writeFixture(t, path, siteYAML(id))
			return jsonPathRequest(t, endpoint, path)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newTestServer(t, "", "")
			handler := srv.Handler(false)
			w := serveRequest(t, handler, tc.req(t, tc.name), http.StatusOK)
			var view app.SitesImportView
			decodeResponse(t, w, &view)
			if len(view.Results) != 1 || view.Results[0].ID != tc.name || view.Results[0].Error != "" ||
				len(view.Sites) != 1 || view.Sites[0].ID != tc.name || len(view.SiteErrors) != 0 {
				t.Fatalf("unexpected import response: %+v", view)
			}

			req := httptest.NewRequest(http.MethodGet, "/api/v1/sites", nil)
			var list app.SitesListView
			decodeResponse(t, serveRequest(t, handler, req, http.StatusOK), &list)
			if !reflect.DeepEqual(view.Sites, list.Sites) || !reflect.DeepEqual(view.Groups, list.Groups) {
				t.Fatalf("import sites/groups = %+v / %+v, GET sites/groups = %+v / %+v", view.Sites, view.Groups, list.Sites, list.Groups)
			}
			for _, group := range view.Groups {
				if group.ID == "fixtures" && reflect.DeepEqual(group.Sites, []string{tc.name}) {
					return
				}
			}
			t.Fatalf("fixtures group missing imported site: %+v", view.Groups)
		})
	}
}

func TestHandlerHostScript(t *testing.T) {
	a := app.New(app.Options{StateDir: t.TempDir()})
	srvNoHost := New(Options{App: a})
	serveRequest(t, srvNoHost.Handler(false), httptest.NewRequest(http.MethodGet, "/host.js", nil), http.StatusNotFound)
	serveRequest(t, srvNoHost.Handler(false), httptest.NewRequest(http.MethodGet, "/host/helper.js", nil), http.StatusNotFound)
	var bootNoHost app.BootstrapView
	decodeResponse(t, serveRequest(t, srvNoHost.Handler(false), httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap", nil), http.StatusOK), &bootNoHost)
	if bootNoHost.HostScript {
		t.Fatal("expected HostScript=false when unset")
	}

	parentDir := t.TempDir()
	hostDir := filepath.Join(parentDir, "host")
	if err := os.MkdirAll(hostDir, 0o700); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(hostDir, "host.js")
	const js = `export function createHost() { return { name: 'TestHost' } }`
	const helperJS = `export const helper = 42`
	writeFixture(t, scriptPath, js)
	writeFixture(t, filepath.Join(hostDir, "helper.js"), helperJS)
	writeFixture(t, filepath.Join(hostDir, "notes.txt"), "not js")
	writeFixture(t, filepath.Join(parentDir, "secret.js"), "secret")
	if err := os.Mkdir(filepath.Join(hostDir, "subdir.js"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(parentDir, "secret.js"), filepath.Join(hostDir, "link.js")); err != nil {
		t.Fatal(err)
	}

	srvWithHost := New(Options{App: a, HostScript: scriptPath})
	handler := srvWithHost.Handler(false)
	w := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/host.js", nil), http.StatusOK)
	if got := w.Body.String(); got != js {
		t.Fatalf("host.js = %q, want %q", got, js)
	}
	helper := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/host/helper.js", nil), http.StatusOK)
	if got := helper.Body.String(); got != helperJS {
		t.Fatalf("helper.js = %q, want %q", got, helperJS)
	}
	if ct := helper.Header().Get("Content-Type"); ct != "application/javascript; charset=utf-8" {
		t.Fatalf("helper.js Content-Type = %q", ct)
	}
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/host/notes.txt", nil), http.StatusNotFound)
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/host/missing.js", nil), http.StatusNotFound)
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/host/..%2fsecret.js", nil), http.StatusNotFound)
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/host/link.js", nil), http.StatusNotFound)
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/host/subdir.js", nil), http.StatusNotFound)

	srvDirHost := New(Options{App: a, HostScript: hostDir})
	serveRequest(t, srvDirHost.Handler(false), httptest.NewRequest(http.MethodGet, "/host.js", nil), http.StatusNotFound)

	var bootWithHost app.BootstrapView
	decodeResponse(t, serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap", nil), http.StatusOK), &bootWithHost)
	if !bootWithHost.HostScript {
		t.Fatal("expected HostScript=true when configured")
	}
}

func TestBootstrapLANURLs(t *testing.T) {
	a := app.New(app.Options{StateDir: t.TempDir()})
	srv := New(Options{App: a})
	handler := srv.Handler(false)

	var before app.BootstrapView
	decodeResponse(t, serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap", nil), http.StatusOK), &before)
	if len(before.LANURLs) != 0 {
		t.Fatalf("expected empty lan_urls, got %v", before.LANURLs)
	}

	want := []string{"http://192.168.10.20:7272/", "http://10.0.0.8:7272/"}
	a.SetLANURLs(want)
	var after app.BootstrapView
	decodeResponse(t, serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap", nil), http.StatusOK), &after)
	if !reflect.DeepEqual(after.LANURLs, want) {
		t.Fatalf("lan_urls = %v, want %v", after.LANURLs, want)
	}
}

func TestHandlerPathListAndCheck(t *testing.T) {
	srv, _ := newTestServer(t, "", "")
	handler := srv.Handler(false)
	dir := t.TempDir()
	child := filepath.Join(dir, "child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "file.txt"), "file")

	t.Run("list", func(t *testing.T) {
		req := jsonPathRequest(t, "/api/v1/path/list", dir)
		var view platform.DirListing
		decodeResponse(t, serveRequest(t, handler, req, http.StatusOK), &view)
		if view.Path != dir || view.Parent != filepath.Dir(dir) ||
			len(view.Entries) != 1 || view.Entries[0] != (platform.DirEntry{Name: "child", Path: child}) {
			t.Fatalf("unexpected directory listing: %+v", view)
		}
	})
	t.Run("check", func(t *testing.T) {
		req := jsonPathRequest(t, "/api/v1/path/check", child)
		var view app.PathCheckView
		decodeResponse(t, serveRequest(t, handler, req, http.StatusOK), &view)
		if !view.OK || view.Path != child || view.Free < 0 || view.WillCreate || view.Error != "" {
			t.Fatalf("unexpected path check response: %+v", view)
		}
	})
	t.Run("check nonexistent", func(t *testing.T) {
		missing := filepath.Join(child, "future")
		req := jsonPathRequest(t, "/api/v1/path/check", missing)
		var view app.PathCheckView
		decodeResponse(t, serveRequest(t, handler, req, http.StatusOK), &view)
		if !view.OK || view.Path != missing || !view.WillCreate || view.Error != "" {
			t.Fatalf("unexpected nonexistent check response: %+v", view)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("path/check must not create %q (err=%v)", missing, err)
		}
	})
	t.Run("mkdir", func(t *testing.T) {
		body, err := json.Marshal(map[string]string{"parent": child, "name": "newdir"})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/path/mkdir", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		var resp struct {
			OK   bool   `json:"ok"`
			Path string `json:"path"`
			Name string `json:"name"`
		}
		decodeResponse(t, serveRequest(t, handler, req, http.StatusOK), &resp)
		want := filepath.Join(child, "newdir")
		if !resp.OK || resp.Path != want || resp.Name != "newdir" {
			t.Fatalf("unexpected mkdir response: %+v", resp)
		}
		if st, err := os.Stat(want); err != nil || !st.IsDir() {
			t.Fatalf("mkdir did not create %q: (%v, %v)", want, st, err)
		}
	})
}

func TestHandlerTaskStreamRange(t *testing.T) {
	const media = "0123456789"
	outDir := t.TempDir()
	cfg := config.Default()
	cfg.Download.OutDir = outDir
	tasks := task.New(func() int { return 1 })
	a := app.New(app.Options{StateDir: t.TempDir(), Config: cfg, Tasks: tasks})
	srv := New(Options{App: a})

	path := filepath.Join(outDir, "video.ts")
	writeFixture(t, path, media)
	tasks.Add(&task.Task{ID: "video", Status: task.StatusDone, OutDir: outDir, Out: path})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/video/stream", nil)
	req.Header.Set("Range", "bytes=0-3")
	w := serveRequest(t, srv.Handler(false), req, http.StatusPartialContent)
	for _, header := range []struct{ name, value string }{
		{"Content-Range", "bytes 0-3/10"},
		{"Content-Length", "4"},
		{"Accept-Ranges", "bytes"},
		{"Content-Type", "video/mp2t"},
		{"X-Content-Type-Options", "nosniff"},
		{"Content-Security-Policy", "default-src 'none'; sandbox"},
	} {
		if got := w.Header().Get(header.name); got != header.value {
			t.Errorf("%s = %q, want %q", header.name, got, header.value)
		}
	}
	if got := w.Body.String(); got != media[:4] {
		t.Errorf("partial body = %q, want %q", got, media[:4])
	}

	tasks.Add(&task.Task{ID: "running", Status: task.StatusRunning, OutDir: outDir, Out: path})
	req = httptest.NewRequest(http.MethodGet, "/api/v1/tasks/running/stream", nil)
	req.Header.Set("Range", "bytes=0-3")
	serveRequest(t, srv.Handler(false), req, http.StatusForbidden)
}

func TestTaskStreamAndCoverHardening(t *testing.T) {
	outDir := t.TempDir()
	outsideDir := t.TempDir()
	cfg := config.Default()
	cfg.Download.OutDir = outDir
	tasks := task.New(func() int { return 1 })
	a := app.New(app.Options{StateDir: t.TempDir(), Config: cfg, Tasks: tasks})
	handler := New(Options{App: a}).Handler(false)

	// Valid done task with .mp4 and poster.jpg inside outDir
	jobDir := filepath.Join(outDir, "ABC-123")
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mp4Path := filepath.Join(jobDir, "ABC-123.mp4")
	posterPath := filepath.Join(jobDir, "poster.jpg")
	writeFixture(t, mp4Path, previewVideo)
	writeFixture(t, posterPath, "\xff\xd8\xff\xe0jpegdata")
	tasks.Add(&task.Task{ID: "ok-task", Status: task.StatusDone, OutDir: outDir, Folder: jobDir, Out: mp4Path})

	w := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/ok-task/stream", nil), http.StatusOK)
	for k, want := range map[string]string{
		"Content-Type":            "video/mp4",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("stream %s = %q, want %q", k, got, want)
		}
	}

	w = serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/ok-task/cover", nil), http.StatusOK)
	for k, want := range map[string]string{
		"Content-Type":            "image/jpeg",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("cover %s = %q, want %q", k, got, want)
		}
	}

	// Non-done task cover rejected
	tasks.Add(&task.Task{ID: "running-cover", Status: task.StatusRunning, OutDir: outDir, Folder: jobDir, Out: mp4Path})
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/running-cover/cover", nil), http.StatusForbidden)

	// Disallowed .html extension on /stream rejected
	htmlPath := filepath.Join(jobDir, "evil.html")
	writeFixture(t, htmlPath, "<html><script>alert(1)</script></html>")
	tasks.Add(&task.Task{ID: "html-stream", Status: task.StatusDone, OutDir: outDir, Folder: jobDir, Out: htmlPath})
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/html-stream/stream", nil), http.StatusForbidden)

	// Symlinked file on /stream rejected
	secretPath := filepath.Join(outsideDir, "secret.mp4")
	writeFixture(t, secretPath, "secret-data")
	symVideo := filepath.Join(jobDir, "link.mp4")
	if err := os.Symlink(secretPath, symVideo); err != nil {
		t.Fatal(err)
	}
	tasks.Add(&task.Task{ID: "sym-stream", Status: task.StatusDone, OutDir: outDir, Folder: jobDir, Out: symVideo})
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/sym-stream/stream", nil), http.StatusForbidden)

	// Symlinked poster on /cover rejected
	symCoverDir := filepath.Join(outDir, "sym-cover")
	if err := os.MkdirAll(symCoverDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secretImg := filepath.Join(outsideDir, "secret.jpg")
	writeFixture(t, secretImg, "\xff\xd8\xff\xe0secret")
	if err := os.Symlink(secretImg, filepath.Join(symCoverDir, "poster.jpg")); err != nil {
		t.Fatal(err)
	}
	tasks.Add(&task.Task{ID: "sym-cover", Status: task.StatusDone, OutDir: outDir, Folder: symCoverDir, Out: mp4Path})
	recSymCover := httptest.NewRecorder()
	handler.ServeHTTP(recSymCover, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/sym-cover/cover", nil))
	if recSymCover.Code != http.StatusForbidden && recSymCover.Code != http.StatusNotFound {
		t.Fatalf("sym-cover status = %d, want 403 or 404, body = %s", recSymCover.Code, recSymCover.Body)
	}
	if strings.Contains(recSymCover.Body.String(), "secret") {
		t.Fatalf("sym-cover leaked target content: %q", recSymCover.Body.String())
	}

	// Symlinked intermediate directory inside outDir rejected
	outsideSub := filepath.Join(outsideDir, "escaped")
	if err := os.MkdirAll(outsideSub, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(outsideSub, "video.mp4"), previewVideo)
	writeFixture(t, filepath.Join(outsideSub, "poster.jpg"), "\xff\xd8\xff\xe0secret")
	symSubDir := filepath.Join(outDir, "dirlink")
	if err := os.Symlink(outsideSub, symSubDir); err != nil {
		t.Fatal(err)
	}
	tasks.Add(&task.Task{ID: "sym-dir", Status: task.StatusDone, OutDir: outDir, Folder: symSubDir, Out: filepath.Join(symSubDir, "video.mp4")})
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/sym-dir/stream", nil), http.StatusForbidden)
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/sym-dir/cover", nil), http.StatusForbidden)

	// Direct path outside task OutDir rejected
	tasks.Add(&task.Task{ID: "outside", Status: task.StatusDone, OutDir: outDir, Folder: outsideSub, Out: filepath.Join(outsideSub, "video.mp4")})
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/outside/stream", nil), http.StatusForbidden)
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/outside/cover", nil), http.StatusForbidden)

	// Completed task in a previous OutDir (after settings changed OutDir) remains playable & serves cover
	prevOutDir := t.TempDir()
	prevJobDir := filepath.Join(prevOutDir, "OLD-001")
	if err := os.MkdirAll(prevJobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	prevMP4 := filepath.Join(prevJobDir, "OLD-001.mp4")
	prevPoster := filepath.Join(prevJobDir, "poster.jpg")
	writeFixture(t, prevMP4, previewVideo)
	writeFixture(t, prevPoster, "\xff\xd8\xff\xe0oldposter")
	tasks.Add(&task.Task{ID: "prev-outdir", Status: task.StatusDone, OutDir: prevOutDir, Folder: prevJobDir, Out: prevMP4})
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/prev-outdir/stream", nil), http.StatusOK)
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/prev-outdir/cover", nil), http.StatusOK)
}

func TestCSRFProtection(t *testing.T) {
	srv, _ := newTestServer(t, "", "")
	handler := srv.Handler(false)

	checkForbidden := func(t *testing.T, req *http.Request) {
		t.Helper()
		w := serveRequest(t, handler, req, http.StatusForbidden)
		var resp errorBody
		decodeResponse(t, w, &resp)
		if resp.Error.Code != "forbidden" {
			t.Fatalf("error.code = %q, want forbidden", resp.Error.Code)
		}
	}

	t.Run("cross-site Sec-Fetch-Site rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"test"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		checkForbidden(t, req)
	})

	t.Run("same-site Sec-Fetch-Site rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"test"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-site")
		checkForbidden(t, req)
	})

	t.Run("mismatched Origin rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"test"}`))
		req.Host = "127.0.0.1:7272"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://evil.example")
		checkForbidden(t, req)
	})

	t.Run("null Origin rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/cache", nil)
		req.Host = "127.0.0.1:7272"
		req.Header.Set("Origin", "null")
		checkForbidden(t, req)
	})

	t.Run("form urlencoded Content-Type rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader("query=test"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		checkForbidden(t, req)
	})

	t.Run("text/plain Content-Type rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"test"}`))
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		checkForbidden(t, req)
	})

	t.Run("multipart on non-upload route rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader("--b--"))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
		checkForbidden(t, req)
	})

	t.Run("same-origin JSON succeeds", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"same-origin"}`))
		req.Host = "127.0.0.1:7272"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Origin", "http://127.0.0.1:7272")
		serveRequest(t, handler, req, http.StatusOK)
	})

	t.Run("same-origin default port normalization succeeds", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"norm-http"}`))
		req.Host = "example.com:80"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Origin", "http://EXAMPLE.COM")
		serveRequest(t, handler, req, http.StatusOK)

		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"norm-https"}`))
		req2.Host = "example.com"
		req2.Header.Set("Content-Type", "application/json")
		req2.Header.Set("Sec-Fetch-Site", "none")
		req2.Header.Set("Origin", "https://example.com:443")
		serveRequest(t, handler, req2, http.StatusOK)
	})

	t.Run("same-origin behind reverse proxy stripping port or rewriting host succeeds", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			host   string
			origin string
		}{
			{name: "nginx strips port", host: "192.168.31.8", origin: "http://192.168.31.8:5666"},
			{name: "gateway rewrites host", host: "localhost", origin: "https://nas.example:62949"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"proxy"}`))
				req.Host = tc.host
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Sec-Fetch-Site", "same-origin")
				req.Header.Set("Origin", tc.origin)
				serveRequest(t, handler, req, http.StatusOK)
			})
		}
	})

	t.Run("null Origin still rejected with same-origin Sec-Fetch-Site", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"sandbox"}`))
		req.Host = "127.0.0.1:7272"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Origin", "null")
		checkForbidden(t, req)
	})

	t.Run("legacy browser without Sec-Fetch-Site handles gateway portless host", func(t *testing.T) {
		// Gateway channel: proxy_set_header Host $host strips port while hostname still matches.
		gwReq := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"legacy-gw"}`))
		gwReq.Host = "192.168.31.8"
		gwReq.Header.Set("Content-Type", "application/json")
		gwReq.Header.Set("Origin", "http://192.168.31.8:5666")
		serveRequest(t, handler, gwReq, http.StatusOK)

		// Gateway channel still rejects cross-host Origin.
		gwCross := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"legacy-gw-evil"}`))
		gwCross.Host = "192.168.31.8"
		gwCross.Header.Set("Content-Type", "application/json")
		gwCross.Header.Set("Origin", "http://evil.example:5666")
		checkForbidden(t, gwCross)

		// Direct channel requires exact host+port match when Sec-Fetch-Site is absent.
		directHandler := srv.Handler(true)
		directMismatch := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"legacy-direct"}`))
		directMismatch.Host = "192.168.31.8"
		directMismatch.Header.Set("Content-Type", "application/json")
		directMismatch.Header.Set("Origin", "http://192.168.31.8:8080")
		serveRequest(t, directHandler, directMismatch, http.StatusForbidden)
	})

	t.Run("non-browser request succeeds", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookmarks", strings.NewReader(`{"query":"cli"}`))
		req.Header.Set("Content-Type", "application/json")
		serveRequest(t, handler, req, http.StatusOK)

		req2 := httptest.NewRequest(http.MethodDelete, "/api/v1/cache", nil)
		serveRequest(t, handler, req2, http.StatusOK)
	})
}

func TestPreviewProxyMIMEAndCSPHardening(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = io.WriteString(w, previewVideo)
		case "/octet-mp4":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, previewVideo)
		case "/octet-junk":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "not a video container at all 123456")
		case "/svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = io.WriteString(w, "<svg xmlns='http://www.w3.org/2000/svg'/>")
		case "/xhtml":
			w.Header().Set("Content-Type", "application/xhtml+xml")
			_, _ = io.WriteString(w, previewVideo)
		case "/js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = io.WriteString(w, "alert(1)")
		case "/range-video":
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Range", "bytes 10-15/100")
			w.Header().Set("Content-Length", "6")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "abcdef")
		case "/range-octet":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Range", "bytes 10-15/100")
			w.Header().Set("Content-Length", "6")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "abcdef")
		case "/range-svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Header().Set("Content-Range", "bytes 10-15/100")
			w.Header().Set("Content-Length", "6")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "abcdef")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	handler := New(Options{App: app.New(app.Options{StateDir: t.TempDir(), Client: client})}).Handler(false)

	checkSecHeaders := func(t *testing.T, w *httptest.ResponseRecorder, wantCT string) {
		t.Helper()
		for k, want := range map[string]string{
			"Content-Type":            wantCT,
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": "default-src 'none'; sandbox",
			"Cache-Control":           "no-store",
		} {
			if got := w.Header().Get(k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
	}

	w := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/preview?url="+url.QueryEscape(upstream.URL+"/mp4"), nil), http.StatusOK)
	checkSecHeaders(t, w, "video/mp4")

	w = serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/preview?url="+url.QueryEscape(upstream.URL+"/octet-mp4"), nil), http.StatusOK)
	checkSecHeaders(t, w, "video/mp4")

	for _, bad := range []string{"/octet-junk", "/svg", "/xhtml", "/js"} {
		serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/preview?url="+url.QueryEscape(upstream.URL+bad), nil), http.StatusBadGateway)
	}

	// Non-zero 206 range with allowlisted video/* succeeds
	req := httptest.NewRequest(http.MethodGet, "/api/v1/preview?url="+url.QueryEscape(upstream.URL+"/range-video"), nil)
	req.Header.Set("Range", "bytes=10-15")
	w = serveRequest(t, handler, req, http.StatusPartialContent)
	checkSecHeaders(t, w, "video/mp4")

	// Non-zero 206 range with octet-stream or svg rejected
	for _, bad := range []string{"/range-octet", "/range-svg"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/preview?url="+url.QueryEscape(upstream.URL+bad), nil)
		req.Header.Set("Range", "bytes=10-15")
		serveRequest(t, handler, req, http.StatusBadGateway)
	}
}

func TestHandleCoverRasterOnly(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		switch r.URL.Path {
		case "/html":
			_, _ = io.WriteString(w, "<html><script>alert(1)</script></html>")
		case "/svg":
			_, _ = io.WriteString(w, "<svg xmlns='http://www.w3.org/2000/svg'/>")
		case "/text":
			_, _ = io.WriteString(w, "plain text")
		default:
			_, _ = io.WriteString(w, "\x89PNG\r\n\x1a\n")
		}
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	core := app.New(app.Options{StateDir: t.TempDir(), Client: client})
	handler := New(Options{App: core}).Handler(false)
	for _, suffix := range []string{"/html", "/svg", "/text"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/cover?url="+url.QueryEscape(upstream.URL+suffix), nil)
		serveRequest(t, handler, req, http.StatusBadRequest)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/cover?url="+url.QueryEscape(upstream.URL+"/png"), nil)
	w := serveRequest(t, handler, req, http.StatusOK)
	for key, want := range map[string]string{
		"Content-Type": "image/png", "X-Content-Type-Options": "nosniff", "Cache-Control": "private, max-age=3600",
	} {
		if got := w.Header().Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}

	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "")
	req = httptest.NewRequest(http.MethodGet, "/api/v1/cover?url="+url.QueryEscape(upstream.URL+"/png"), nil)
	serveRequest(t, handler, req, http.StatusBadRequest)
}

func TestHandlePostDiagRejectsNull(t *testing.T) {
	srv, _ := newTestServer(t, "", "")
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diag", bytes.NewBufferString("null"))
	req.Header.Set("Content-Type", "application/json")
	serveRequest(t, srv.Handler(false), req, http.StatusBadRequest)
}

const previewVideo = "\x00\x00\x00\x18ftypisom\x00\x00\x00\x00isommp42"

func TestPreviewEvictsCorruptCacheAndRejectsHTML(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/declared" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		} else {
			w.Header().Set("Content-Type", "video/mp4")
		}
		_, _ = io.WriteString(w, "<html><body>upstream error</body></html>")
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	handler := New(Options{App: app.New(app.Options{StateDir: stateDir, Client: client})}).Handler(false)
	cacheDir := filepath.Join(stateDir, "cache", "preview")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"/declared", "/mislabeled"} {
		rawURL := upstream.URL + suffix
		cachePath := filepath.Join(cacheDir, fmt.Sprintf("%x-preview.mp4", sha1.Sum([]byte(rawURL))))
		writeFixture(t, cachePath, "<html>corrupt cache</html>")
		req := httptest.NewRequest(http.MethodGet, "/api/v1/preview?url="+url.QueryEscape(rawURL), nil)
		serveRequest(t, handler, req, http.StatusBadGateway)
		if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
			t.Fatalf("invalid cache file still present: %v", err)
		}
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("upstream requests = %d, want 2", got)
	}
}

func TestPreviewColdRange(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	full := make(chan struct{}, 1)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Range"); got != "bytes=0-1" {
			full <- struct{}{}
			http.Error(w, "missing range", http.StatusBadRequest)
			return
		}
		if got := r.Referer(); got != "https://example.com/" {
			t.Errorf("Referer = %q", got)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Range", "bytes 0-1/100000000")
		w.Header().Set("Content-Length", "2")
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, previewVideo[:2])
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer close(release)
	client, err := transport.New(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	handler := New(Options{App: app.New(app.Options{StateDir: stateDir, Client: client})}).Handler(false)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/preview?url="+url.QueryEscape(upstream.URL)+"&page="+url.QueryEscape("https://example.com/watch"), nil)
	req.Header.Set("Range", "bytes=0-1")
	w := serveRequest(t, handler, req, http.StatusPartialContent)
	for key, want := range map[string]string{
		"Content-Type": "video/mp4", "Content-Range": "bytes 0-1/100000000", "Content-Length": "2", "Accept-Ranges": "bytes",
	} {
		if got := w.Header().Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if w.Body.String() != previewVideo[:2] || len(full) != 0 {
		t.Fatalf("probe body = %q, full upstream requests = %d", w.Body, len(full))
	}
	files, err := filepath.Glob(filepath.Join(stateDir, "cache", "preview", "*"))
	if err != nil || len(files) != 0 {
		t.Fatalf("probe left cache files %v, %v", files, err)
	}
}

func TestPreviewColdIfRangeMismatch(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Range") != "bytes=0-1" || r.Header.Get("If-Range") != `"old-preview"` {
			t.Errorf("upstream headers = %v", r.Header)
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("ETag", `"new-preview"`)
		http.ServeContent(w, r, "preview.mp4", time.Time{}, strings.NewReader(previewVideo))
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	handler := New(Options{App: app.New(app.Options{StateDir: t.TempDir(), Client: client})}).Handler(false)
	path := "/api/v1/preview?url=" + url.QueryEscape(upstream.URL)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Range", "bytes=0-1")
	req.Header.Set("If-Range", `"old-preview"`)
	w := serveRequest(t, handler, req, http.StatusOK)
	if w.Body.String() != previewVideo || w.Header().Get("Content-Range") != "" {
		t.Fatalf("preview response = %q, headers = %v", w.Body, w.Header())
	}

	req = httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Range", "bytes=0-1")
	w = serveRequest(t, handler, req, http.StatusPartialContent)
	if w.Body.String() != previewVideo[:2] || requests.Load() != 1 {
		t.Fatalf("cached preview = %q, upstream requests = %d", w.Body, requests.Load())
	}
}

func TestPreviewServesLocalRangeAfterFullResponse(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "video/webm")
		_, _ = io.WriteString(w, "\x1a\x45\xdf\xa3"+previewVideo)
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	handler := New(Options{App: app.New(app.Options{StateDir: t.TempDir(), Client: client})}).Handler(false)
	endpoint := "/api/v1/preview?url=" + url.QueryEscape(upstream.URL)
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, endpoint, nil), http.StatusOK)
	req := httptest.NewRequest(http.MethodGet, endpoint, nil)
	req.Header.Set("Range", "bytes=0-1")
	w := serveRequest(t, handler, req, http.StatusPartialContent)
	if hits.Load() != 1 || w.Header().Get("Content-Type") != "video/webm" || w.Body.String() != "\x1a\x45" {
		t.Fatalf("cached range headers = %v, body = %q, upstream hits = %d", w.Header(), w.Body, hits.Load())
	}
}

func TestSitesImportRejectsCorruptZIP(t *testing.T) {
	const endpoint = "/api/v1/sites/import"
	srv, _ := newTestServer(t, "", "")
	handler := srv.Handler(false)
	path := filepath.Join(t.TempDir(), "broken.zip")
	writeFixture(t, path, "not a ZIP")
	var data bytes.Buffer
	form := multipart.NewWriter(&data)
	part, err := form.CreateFormFile("file", "broken.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "not a ZIP"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	upload := httptest.NewRequest(http.MethodPost, endpoint, &data)
	upload.Header.Set("Content-Type", form.FormDataContentType())
	for _, req := range []*http.Request{jsonPathRequest(t, endpoint, path), upload} {
		var response errorBody
		decodeResponse(t, serveRequest(t, handler, req, http.StatusBadRequest), &response)
		if response.Error.Code != "invalid_input" || response.Error.Message == "" {
			t.Fatalf("corrupt ZIP response = %+v", response)
		}
	}
}

func TestPreviewStreamsLargeAndDiscardsIncompleteCache(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	const largeSize = (64 << 20) + 1
	const blockSize = 64 << 10
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		if r.URL.Path == "/incomplete" {
			w.Header().Set("Content-Length", "1024")
			_, _ = io.WriteString(w, previewVideo)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(largeSize))
		_, _ = io.WriteString(w, previewVideo)
		block := make([]byte, blockSize)
		for left := largeSize - len(previewVideo); left > 0; left -= blockSize {
			if _, err := w.Write(block[:min(left, len(block))]); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	client, err := transport.New(10 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	server := httptest.NewServer(New(Options{App: app.New(app.Options{StateDir: stateDir, Client: client})}).Handler(false))
	defer server.Close()
	for _, tc := range []struct {
		path string
		size int64
		err  error
	}{
		{"/large", largeSize, nil},
		{"/incomplete", int64(len(previewVideo)), io.ErrUnexpectedEOF},
	} {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := server.Client().Get(server.URL + "/api/v1/preview?url=" + url.QueryEscape(upstream.URL+tc.path))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			n, err := io.Copy(io.Discard, resp.Body)
			if resp.StatusCode != http.StatusOK || n != tc.size || err != tc.err {
				t.Fatalf("preview status = %d, copied %d bytes, error = %v", resp.StatusCode, n, err)
			}
		})
	}
	files, err := filepath.Glob(filepath.Join(stateDir, "cache", "preview", "*"))
	if err != nil || len(files) != 0 {
		t.Fatalf("unexpected cache files %v, %v", files, err)
	}
}

func TestPreviewColdRangeUpstreamResponses(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	for _, tc := range []struct {
		name         string
		firstStatus  int
		wantStatus   int
		wantRange    string
		wantBody     string
		wantRequests int32
	}{
		{"range ignored", http.StatusOK, http.StatusPartialContent, fmt.Sprintf("bytes 0-1/%d", len(previewVideo)), previewVideo[:2], 1},
		{"range unsatisfiable", http.StatusRequestedRangeNotSatisfiable, http.StatusRequestedRangeNotSatisfiable, "bytes */123", "", 1},
		{"retry after service unavailable", http.StatusServiceUnavailable, http.StatusPartialContent, fmt.Sprintf("bytes 0-1/%d", len(previewVideo)), previewVideo[:2], 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Range"); got != "bytes=0-1" {
					t.Errorf("upstream Range = %q", got)
				}
				if requests.Add(1) == 1 && tc.firstStatus != http.StatusOK {
					if tc.firstStatus == http.StatusRequestedRangeNotSatisfiable {
						w.Header().Set("Content-Range", "bytes */123")
					}
					http.Error(w, "upstream error", tc.firstStatus)
					return
				}
				w.Header().Set("Content-Type", "video/mp4")
				_, _ = io.WriteString(w, previewVideo)
			}))
			defer upstream.Close()
			client, err := transport.New(time.Second)
			if err != nil {
				t.Fatal(err)
			}
			handler := New(Options{App: app.New(app.Options{StateDir: t.TempDir(), Client: client})}).Handler(false)
			endpoint := "/api/v1/preview?url=" + url.QueryEscape(upstream.URL)
			req := httptest.NewRequest(http.MethodGet, endpoint, nil)
			req.Header.Set("Range", "bytes=0-1")
			w := serveRequest(t, handler, req, tc.wantStatus)
			if w.Header().Get("Content-Range") != tc.wantRange || w.Body.String() != tc.wantBody {
				t.Fatalf("Content-Range = %q, body = %q", w.Header().Get("Content-Range"), w.Body.String())
			}
			if tc.wantStatus == http.StatusPartialContent {
				w := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, endpoint, nil), http.StatusOK)
				if w.Body.String() != previewVideo {
					t.Fatalf("cached body = %q", w.Body.String())
				}
			}
			if got := requests.Load(); got != tc.wantRequests {
				t.Fatalf("upstream requests = %d, want %d", got, tc.wantRequests)
			}
		})
	}
}

func TestTaskCompletedTSLivePlaylist(t *testing.T) {
	srv, mgr := newTestServer(t, "", "")
	handler := srv.Handler(false)
	out := filepath.Join(t.TempDir(), "video.ts")
	writeFixture(t, out, "ts-data")
	mgr.Add(&task.Task{ID: "done-ts", Status: task.StatusDone, Out: out, Total: 5})
	w := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/done-ts/live.m3u8", nil), http.StatusOK)
	if w.Header().Get("Content-Type") != "application/vnd.apple.mpegurl; charset=utf-8" ||
		!strings.Contains(w.Body.String(), "\nstream\n") || !strings.Contains(w.Body.String(), "#EXT-X-ENDLIST") {
		t.Fatalf("completed TS playlist = %q, headers = %v", w.Body, w.Header())
	}
	mgr.Add(&task.Task{ID: "running", Status: task.StatusRunning, Out: out})
	serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/running/live.m3u8", nil), http.StatusNotFound)
}

func TestHLSProxyRoutes(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/video.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:4,\nseg0.jpeg\n#EXT-X-ENDLIST\n")
		case "/seg0.jpeg":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{0x47, 0x00, 0x10, 0x01})
		case "/evil.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<html><script>alert(1)</script></html>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	client, err := transport.New(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	handler := New(Options{App: app.New(app.Options{StateDir: t.TempDir(), Client: client})}).Handler(false)
	w := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/hls/playlist?url="+url.QueryEscape(upstream.URL+"/video.m3u8"), nil), http.StatusOK)
	if !strings.Contains(w.Header().Get("Content-Type"), "mpegurl") || !strings.Contains(w.Body.String(), "segment?url=") {
		t.Fatalf("playlist response = %q, headers = %v", w.Body, w.Header())
	}
	seg := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/hls/segment?url="+url.QueryEscape(upstream.URL+"/seg0.jpeg"), nil), http.StatusOK)
	if seg.Header().Get("Content-Type") != "video/mp2t" || !bytes.Equal(seg.Body.Bytes(), []byte{0x47, 0x00, 0x10, 0x01}) {
		t.Fatalf("segment response = %x, headers = %v", seg.Body.Bytes(), seg.Header())
	}
	if seg.Header().Get("X-Content-Type-Options") != "nosniff" || seg.Header().Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
		t.Fatalf("segment security headers = %v", seg.Header())
	}
	evil := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/hls/segment?url="+url.QueryEscape(upstream.URL+"/evil.html"), nil), http.StatusOK)
	if evil.Header().Get("Content-Type") != "application/octet-stream" ||
		evil.Header().Get("X-Content-Type-Options") != "nosniff" ||
		evil.Header().Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
		t.Fatalf("evil html segment headers = %v", evil.Header())
	}
}

func TestBookmarkRoutes(t *testing.T) {
	const endpoint = "/api/v1/bookmarks"
	srv, _ := newTestServer(t, "", "")
	handler := srv.Handler(false)
	type response struct {
		Bookmark  app.Bookmark   `json:"bookmark"`
		Bookmarks []app.Bookmark `json:"bookmarks"`
	}
	request := func(method, path, body string, status int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		return serveRequest(t, handler, req, status)
	}
	checkList := func(w *httptest.ResponseRecorder, want []app.Bookmark) {
		t.Helper()
		var got response
		decodeResponse(t, w, &got)
		if !reflect.DeepEqual(got.Bookmarks, want) {
			t.Fatalf("bookmarks = %#v, want %#v", got.Bookmarks, want)
		}
	}

	checkList(request(http.MethodGet, endpoint, "", http.StatusOK), []app.Bookmark{})
	request(http.MethodPost, endpoint, `{"query":"  "}`, http.StatusBadRequest)

	var added response
	decodeResponse(t, request(http.MethodPost, endpoint, `{"query":" Example ","kind":"CAST","group":"Main"}`, http.StatusOK), &added)
	if added.Bookmark.ID == "" || added.Bookmark.Query != "Example" || added.Bookmark.Label != "Example" ||
		added.Bookmark.Kind != "cast" || !reflect.DeepEqual(added.Bookmarks, []app.Bookmark{added.Bookmark}) {
		t.Fatalf("add response = %+v", added)
	}

	var updated response
	decodeResponse(t, request(http.MethodPost, endpoint, `{"query":"EXAMPLE","group":"main","label":"New label","kind":" cast "}`, http.StatusOK), &updated)
	if updated.Bookmark.ID != added.Bookmark.ID || updated.Bookmark.Label != "New label" || updated.Bookmark.Kind != "cast" ||
		!reflect.DeepEqual(updated.Bookmarks, []app.Bookmark{updated.Bookmark}) {
		t.Fatalf("update response = %+v", updated)
	}
	checkList(request(http.MethodGet, endpoint, "", http.StatusOK), updated.Bookmarks)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/bootstrap", nil)
	checkList(serveRequest(t, handler, req, http.StatusOK), updated.Bookmarks)

	path := endpoint + "/" + updated.Bookmark.ID
	checkList(request(http.MethodDelete, path, "", http.StatusOK), []app.Bookmark{})
	request(http.MethodDelete, path, "", http.StatusNotFound)
}

func TestFavoritesAndHistoryRoutes(t *testing.T) {
	const favorites = "/api/v1/favorites"
	const history = "/api/v1/history"
	srv, _ := newTestServer(t, "", "")
	handler := srv.Handler(false)
	type response struct {
		Favorite  app.Favorite            `json:"favorite"`
		Favorites []app.Favorite          `json:"favorites"`
		History   []app.SearchHistoryItem `json:"history"`
	}
	request := func(method, path, body string, status int) response {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := serveRequest(t, handler, req, status)
		var got response
		if status == http.StatusOK {
			decodeResponse(t, w, &got)
		}
		return got
	}
	if got := request(http.MethodGet, favorites, "", http.StatusOK).Favorites; got == nil || len(got) != 0 {
		t.Fatalf("initial favorites = %#v", got)
	}
	if got := request(http.MethodGet, history, "", http.StatusOK).History; got == nil || len(got) != 0 {
		t.Fatalf("initial history = %#v", got)
	}
	request(http.MethodPost, favorites, `{"url":"file:///video"}`, http.StatusBadRequest)
	added := request(http.MethodPost, favorites, `{"url":" https://example.com/video#first ","code":"ABC-123"}`, http.StatusOK)
	if added.Favorite.ID == "" || added.Favorite.URL != "https://example.com/video" || added.Favorite.Title != "ABC-123" ||
		!reflect.DeepEqual(added.Favorites, []app.Favorite{added.Favorite}) {
		t.Fatalf("add response = %+v", added)
	}
	updated := request(http.MethodPost, favorites, `{"url":"https://example.com/video#second","title":"Updated"}`, http.StatusOK)
	if updated.Favorite.ID != added.Favorite.ID || updated.Favorite.Title != "Updated" ||
		!reflect.DeepEqual(updated.Favorites, []app.Favorite{updated.Favorite}) {
		t.Fatalf("update response = %+v", updated)
	}
	if got := request(http.MethodGet, favorites, "", http.StatusOK).Favorites; !reflect.DeepEqual(got, updated.Favorites) {
		t.Fatalf("listed favorites = %+v, want %+v", got, updated.Favorites)
	}

	srv.app.RecordSearchHistory("First", "main", "")
	wantHistory := srv.app.RecordSearchHistory("Second", "main", "")
	listed := request(http.MethodGet, history, "", http.StatusOK).History
	if !reflect.DeepEqual(listed, wantHistory) {
		t.Fatalf("listed history = %+v, want %+v", listed, wantHistory)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/bootstrap", nil)
	var boot app.BootstrapView
	decodeResponse(t, serveRequest(t, handler, req, http.StatusOK), &boot)
	if !reflect.DeepEqual(boot.Favorites, updated.Favorites) || !reflect.DeepEqual(boot.History, wantHistory) {
		t.Fatalf("bootstrap favorites = %+v, history = %+v", boot.Favorites, boot.History)
	}

	path := favorites + "/" + updated.Favorite.ID
	if got := request(http.MethodDelete, path, "", http.StatusOK).Favorites; got == nil || len(got) != 0 {
		t.Fatalf("favorites after deletion = %#v", got)
	}
	request(http.MethodDelete, path, "", http.StatusNotFound)
	path = history + "/" + wantHistory[0].ID
	if got := request(http.MethodDelete, path, "", http.StatusOK).History; !reflect.DeepEqual(got, wantHistory[1:]) {
		t.Fatalf("history after deletion = %+v, want %+v", got, wantHistory[1:])
	}
	request(http.MethodDelete, path, "", http.StatusNotFound)
	if got := request(http.MethodDelete, history, "", http.StatusOK).History; got == nil || len(got) != 0 {
		t.Fatalf("cleared history = %#v", got)
	}
}

func TestDeleteTaskFilesRoute(t *testing.T) {
	srv, mgr := newTestServer(t, "", "")
	handler := srv.Handler(false)
	outdir, outside := t.TempDir(), t.TempDir()
	video, external := filepath.Join(outdir, "video.ts"), filepath.Join(outside, "external.ts")
	writeFixture(t, video, "video")
	writeFixture(t, external, "external")
	mgr.Add(&task.Task{ID: "video", OutDir: outdir, Out: video})
	mgr.Add(&task.Task{ID: "external", OutDir: outdir, Out: external})
	w := serveRequest(t, handler, httptest.NewRequest(http.MethodDelete, "/api/v1/tasks/video?delete_files=1", nil), http.StatusForbidden)
	var denied errorBody
	decodeResponse(t, w, &denied)
	if denied.Error.Code != "forbidden" || !strings.Contains(denied.Error.Message, "允许删除") {
		t.Fatalf("delete rejection = %+v", denied)
	}
	if _, ok := mgr.Get("video"); !ok {
		t.Fatal("forbidden deletion removed the task")
	}
	if _, err := os.Stat(video); err != nil {
		t.Fatal(err)
	}

	serveRequest(t, handler, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(`{"download":{"allow_delete_files":true}}`)), http.StatusOK)
	serveRequest(t, handler, httptest.NewRequest(http.MethodDelete, "/api/v1/tasks/video?delete_files=true", nil), http.StatusOK)
	serveRequest(t, handler, httptest.NewRequest(http.MethodDelete, "/api/v1/tasks/external?delete_files=1", nil), http.StatusOK)
	if len(mgr.List()) != 0 {
		t.Fatalf("tasks remaining = %+v", mgr.List())
	}
	if _, err := os.Stat(video); !os.IsNotExist(err) {
		t.Fatalf("owned video still present: %v", err)
	}
	if body, err := os.ReadFile(external); err != nil || string(body) != "external" {
		t.Fatalf("outside video = %q, %v", body, err)
	}
}

func TestBatchTaskRoutes(t *testing.T) {
	srv, mgr := newTestServer(t, "", "")
	path := filepath.Join(t.TempDir(), "done.ts")
	writeFixture(t, path, "keep")
	for _, status := range []task.Status{task.StatusError, task.StatusPaused, task.StatusDone, task.StatusQueued, task.StatusRunning} {
		job := &task.Task{ID: string(status), Status: status, Phase: string(status)}
		if status == task.StatusDone {
			job.Out = path
			job.OutDir = filepath.Dir(path)
		}
		mgr.Add(job)
	}
	mgr.Add(&task.Task{ID: "sys-paused", Status: task.StatusPaused, Phase: "paused", AutoResume: true})
	post := func(action string, want int) {
		t.Helper()
		w := serveRequest(t, srv.Handler(false), httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+action, nil), http.StatusOK)
		var response struct {
			Count int `json:"count"`
		}
		decodeResponse(t, w, &response)
		if response.Count != want {
			t.Fatalf("%s = %d, want %d", action, response.Count, want)
		}
	}
	post("retry-failed", 1)
	if job, ok := mgr.Get("error"); !ok || job.Status != task.StatusQueued || job.Phase != "queued" {
		t.Fatalf("retried error = %+v", job)
	}
	if job, ok := mgr.Get("paused"); !ok || job.Status != task.StatusPaused {
		t.Fatalf("paused task should not be retried by retry-failed: %+v", job)
	}
	if job, ok := mgr.Get("sys-paused"); !ok || job.Status != task.StatusPaused {
		t.Fatalf("sys-paused task should not be retried by retry-failed: %+v", job)
	}
	post("retry-failed", 0)
	post("clear-done", 1)
	post("clear-done", 0)
	if jobs := mgr.List(); len(jobs) != 5 {
		t.Fatalf("remaining jobs = %+v", jobs)
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != "keep" {
		t.Fatalf("completed output = %q, %v", body, err)
	}

	batch := func(body string, wantStatus int) app.BatchTaskActionResp {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/batch", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := serveRequest(t, srv.Handler(false), req, wantStatus)
		var resp app.BatchTaskActionResp
		if wantStatus == http.StatusOK {
			decodeResponse(t, w, &resp)
		}
		return resp
	}
	if r := batch(`{"action":"cancel","ids":["queued","queued","missing"]}`, http.StatusOK); r.Count != 1 || len(r.Failed) != 1 {
		t.Fatalf("batch cancel = %+v", r)
	}
	if job, ok := mgr.Get("queued"); !ok || job.Status != task.StatusPaused || job.AutoResume {
		t.Fatalf("batch canceled queued = %+v", job)
	}
	if r := batch(`{"action":"retry","ids":["paused","sys-paused"]}`, http.StatusOK); r.Count != 2 || len(r.Failed) != 0 {
		t.Fatalf("batch retry = %+v", r)
	}
	batch(`{"action":"delete","ids":["paused"],"delete_files":true}`, http.StatusForbidden)
	if r := batch(`{"action":"delete","ids":["paused","sys-paused"]}`, http.StatusOK); r.Count != 2 {
		t.Fatalf("batch delete = %+v", r)
	}
}

func TestPauseAllAndResumeAllRoutes(t *testing.T) {
	srv, mgr := newTestServer(t, "", "")
	handler := srv.Handler(false)
	mgr.Add(&task.Task{ID: "q1", Status: task.StatusQueued, Phase: "queued"})
	mgr.Add(&task.Task{ID: "q2", Status: task.StatusQueued, Phase: "queued"})
	mgr.Add(&task.Task{ID: "e1", Status: task.StatusError, Phase: "error"})
	mgr.Add(&task.Task{ID: "d1", Status: task.StatusDone, Phase: "done"})

	postCount := func(action string, want int) {
		t.Helper()
		w := serveRequest(t, handler, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+action, nil), http.StatusOK)
		var resp struct {
			Count int `json:"count"`
		}
		decodeResponse(t, w, &resp)
		if resp.Count != want {
			t.Fatalf("%s count = %d, want %d", action, resp.Count, want)
		}
	}

	postCount("pause-all", 2)
	postCount("pause-all", 0)
	for _, id := range []string{"q1", "q2"} {
		if job, ok := mgr.Get(id); !ok || job.Status != task.StatusPaused || job.AutoResume {
			t.Fatalf("after pause-all %s = %+v", id, job)
		}
	}
	if job, _ := mgr.Get("e1"); job.Status != task.StatusError {
		t.Fatalf("error task should stay error after pause-all: %+v", job)
	}

	postCount("resume-all", 2)
	postCount("resume-all", 0)
	for _, id := range []string{"q1", "q2"} {
		if job, ok := mgr.Get(id); !ok || job.Status != task.StatusQueued {
			t.Fatalf("after resume-all %s = %+v", id, job)
		}
	}
	if job, _ := mgr.Get("e1"); job.Status != task.StatusError {
		t.Fatalf("error task should stay error after resume-all: %+v", job)
	}
}

func TestPrioritizeTaskRoute(t *testing.T) {
	srv, mgr := newTestServer(t, "", "")
	handler := srv.Handler(false)
	mgr.Add(&task.Task{ID: "queued", Status: task.StatusQueued, Phase: "queued"})
	mgr.Add(&task.Task{ID: "paused", Status: task.StatusPaused, Phase: "paused"})
	mgr.Add(&task.Task{ID: "done", Status: task.StatusDone, Phase: "done"})

	serveRequest(t, handler, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/queued/prioritize", nil), http.StatusOK)
	serveRequest(t, handler, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/paused/prioritize", nil), http.StatusOK)
	serveRequest(t, handler, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/done/prioritize", nil), http.StatusConflict)
	serveRequest(t, handler, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/missing/prioritize", nil), http.StatusConflict)

	q, _ := mgr.Get("queued")
	p, _ := mgr.Get("paused")
	if p.Status != task.StatusQueued || p.Priority <= q.Priority || q.Priority <= 0 {
		t.Fatalf("priorities = queued:%+v paused:%+v", q, p)
	}

	serveRequest(t, handler, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/done/play", nil), http.StatusOK)
	if tk, ok := mgr.Get("done"); !ok || tk.PlayScore != 1.0 || tk.LastPlayed == 0 {
		t.Fatalf("played task = %+v, want PlayScore=1.0 & LastPlayed>0", tk)
	}
	serveRequest(t, handler, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/missing/play", nil), http.StatusNotFound)
}

func TestProxySettingsAndProbeRoutes(t *testing.T) {
	srv, _ := newTestServer(t, "", "")
	handler := srv.Handler(false)
	const settings = "/api/v1/settings"
	const probe = "/api/v1/proxy/test"
	serveRequest(t, handler, httptest.NewRequest(http.MethodPut, settings, strings.NewReader(`{"download":{"proxy":"ftp://localhost"}}`)), http.StatusBadRequest)
	w := serveRequest(t, handler, httptest.NewRequest(http.MethodPost, probe, strings.NewReader(`{"proxy":"broken"}`)), http.StatusOK)
	var result app.ProxyTestResult
	decodeResponse(t, w, &result)
	if result.OK || result.Error == "" || result.ElapsedMS != nil {
		t.Fatalf("invalid probe = %+v", result)
	}
	serveRequest(t, handler, httptest.NewRequest(http.MethodPost, probe, strings.NewReader(`{`)), http.StatusBadRequest)
}

func TestQuickAddRoute(t *testing.T) {
	srv, mgr := newTestServer(t, "", "")
	handler := srv.Handler(false)
	const path = "/api/v1/quick-add"
	w := serveRequest(t, handler, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"text":"标题，无链接"}`)), http.StatusBadRequest)
	var failure errorBody
	decodeResponse(t, w, &failure)
	if failure.Error.Code != "invalid_input" || failure.Error.Message != "未检测到有效 http(s) 链接" {
		t.Fatalf("quick-add error = %+v", failure)
	}
	w = serveRequest(t, handler, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{
		"text":"Safari 分享标题\n(https://1.1.1.1/first.m3u8)。 https://1.1.1.1/second.m3u8",
		"url":"https://1.1.1.1/first.m3u8","quality":"720p"
	}`)), http.StatusOK)
	var result app.QuickAddResp
	decodeResponse(t, w, &result)
	if !result.OK || result.Message != "已加入下载：2 个任务" || len(result.Created) != 2 || len(result.Failed) != 0 {
		t.Fatalf("quick-add response = %+v", result)
	}
	for i, want := range []string{"https://1.1.1.1/first.m3u8", "https://1.1.1.1/second.m3u8"} {
		job, ok := mgr.Get(result.Created[i]["id"])
		if !ok || job.URL != want || job.Quality != "720p" {
			t.Fatalf("created job = %+v, want %s at 720p", job, want)
		}
	}
}

func TestTaxonomySearchRoute(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/studios/Real%20Works" || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `<article><a href="/real-101"><h2>Result</h2></a></article>`)
	}))
	defer upstream.Close()
	dir := t.TempDir()
	sites, err := profile.NewStore(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a := app.New(app.Options{StateDir: dir, Sites: sites, Client: client})
	pack := fmt.Appendf(nil, `id: fixture
name: Fixture
group: fixtures
search:
  strategy: html
  base: %s
  path: /search/{query}
  paths:
    studio: /studios/{query}
  card:
    split: '<article>'
    link: 'href="([^"]+)"'
    title: '<h2>(.*?)</h2>'
resolve:
  strategy: page
`, upstream.URL)
	if _, err := a.ImportSiteBytes("fixture.yaml", pack, false); err != nil {
		t.Fatal(err)
	}
	handler := New(Options{App: a}).Handler(false)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/search", strings.NewReader(`{"q":"Real Works","group":"fixtures","kind":"studio","page":1}`))
	req.Header.Set("Content-Type", "application/json")
	var result app.SearchResp
	decodeResponse(t, serveRequest(t, handler, req, http.StatusOK), &result)
	if len(result.Sections) != 1 || len(result.Sections[0].Results) != 1 ||
		result.Sections[0].Results[0].URL != upstream.URL+"/real-101" {
		t.Fatalf("search result = %+v", result)
	}
	var history struct {
		Items []app.SearchHistoryItem `json:"history"`
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/history", nil)
	decodeResponse(t, serveRequest(t, handler, req, http.StatusOK), &history)
	if len(history.Items) != 1 || history.Items[0].Query != "Real Works" || history.Items[0].Kind != "studio" {
		t.Fatalf("history = %+v", history.Items)
	}
}

func TestHandlerCacheStatsAndClear(t *testing.T) {
	srv, _ := newTestServer(t, "", "")
	handler := srv.Handler(false)
	var before app.CacheStatsView
	decodeResponse(t, serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/cache", nil), http.StatusOK), &before)
	var after app.CacheStatsView
	decodeResponse(t, serveRequest(t, handler, httptest.NewRequest(http.MethodDelete, "/api/v1/cache", nil), http.StatusOK), &after)
	if after.TotalBytes != 0 || after.Files != 0 {
		t.Fatalf("unexpected cache after clear: %+v", after)
	}
}

func TestHandlerBackupExportAndRestore(t *testing.T) {
	srv, tasks := newTestServer(t, "sec-token", "")
	tasks.Add(&task.Task{ID: "done-1", URL: "https://media.example/1", Title: "Demo", Status: task.StatusDone, Phase: "done"})

	// Protected when requireAuth=true.
	serveRequest(t, srv.Handler(true), httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil), http.StatusUnauthorized)

	// Export over gateway channel (or authenticated).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)
	req.Header.Set("Authorization", "Bearer sec-token")
	w := serveRequest(t, srv.Handler(true), req, http.StatusOK)
	if ct := w.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip", ct)
	}
	blob := append([]byte(nil), w.Body.Bytes()...)

	// Restore into a fresh server via multipart upload.
	srv2, tasks2 := newTestServer(t, "", "")
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "backup.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(blob); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	restoreReq := httptest.NewRequest(http.MethodPost, "/api/v1/backup/restore", &body)
	restoreReq.Header.Set("Content-Type", mw.FormDataContentType())
	var resp app.RestoreBackupResp
	decodeResponse(t, serveRequest(t, srv2.Handler(false), restoreReq, http.StatusOK), &resp)
	if !resp.OK || !resp.Config || resp.Tasks != 1 {
		t.Fatalf("unexpected restore response: %+v", resp)
	}
	if got := tasks2.List(); len(got) != 1 || got[0].ID != "done-1" {
		t.Fatalf("restored tasks = %+v", got)
	}
}

func TestHandlerCreateTasksBatchOptionsAndManualPause(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/clip/index.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:1,\nseg.ts\n")
		case "/watch/multi":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<html><head><title>Multi Page</title></head><body>
				<script>
					var a = "https://cdn.example/one/master.m3u8";
					var b = "https://cdn.example/two/master.m3u8";
				</script>
			</body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	dir := t.TempDir()
	sitesDir := filepath.Join(dir, "sites")
	if err := os.MkdirAll(sitesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	siteYAML := "id: multi\nname: Multi\ngroup: video\nsearch:\n  strategy: none\n  hosts: [127.0.0.1]\nresolve:\n  strategy: page\n  extract:\n    - type: html\n  streams:\n    select: all\n"
	writeFixture(t, filepath.Join(sitesDir, "multi.yaml"), siteYAML)

	sites, err := profile.NewStore(sitesDir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := transport.New(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(func() int { return 2 })
	var ran atomic.Int32
	mgr.SetRunner(func(ctx context.Context, tk *task.Task) task.Result {
		ran.Add(1)
		return task.Result{File: filepath.Join(dir, tk.Slug+".mp4")}
	})
	defer mgr.Stop()

	a := app.New(app.Options{StateDir: dir, Sites: sites, Client: client, Tasks: mgr})
	handler := New(Options{App: a}).Handler(false)

	postTasks := func(payload map[string]any, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		return serveRequest(t, handler, req, wantStatus)
	}

	// 1. Direct URL + multi-stream page with paused=true, multi_stream="first", referer="https://origin.example/p"
	directURL := upstream.URL + "/clip/index.m3u8"
	multiURL := upstream.URL + "/watch/multi"
	w := postTasks(map[string]any{
		"urls":         []string{directURL, multiURL},
		"paused":       true,
		"multi_stream": "first",
		"referer":      "https://origin.example/p",
	}, http.StatusOK)
	var created app.CreateTasksResp
	decodeResponse(t, w, &created)
	if len(created.Created) != 2 || len(created.Failed) != 0 || len(created.NeedStreams) != 0 {
		t.Fatalf("POST /api/v1/tasks response = %+v, want 2 created + 0 failed", created)
	}
	if ran.Load() != 0 {
		t.Fatalf("paused tasks should not have started running, ran=%d", ran.Load())
	}

	// Verify GET /api/v1/tasks JSON payload exposes status="paused" and auto_resume=false explicitly
	listRec := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil), http.StatusOK)
	var rawList struct {
		Tasks []map[string]any `json:"tasks"`
	}
	decodeResponse(t, listRec, &rawList)
	if len(rawList.Tasks) != 2 {
		t.Fatalf("GET /api/v1/tasks count = %d, want 2", len(rawList.Tasks))
	}
	for i, rawTask := range rawList.Tasks {
		if rawTask["status"] != string(task.StatusPaused) {
			t.Fatalf("raw task %d status = %v, want %q", i, rawTask["status"], task.StatusPaused)
		}
		autoResume, exists := rawTask["auto_resume"]
		if !exists || autoResume != false {
			t.Fatalf("raw task %d auto_resume = (%v, exists=%v), want (false, true)", i, autoResume, exists)
		}
	}

	var list app.TasksListView
	decodeResponse(t, listRec, &list)
	var directFound, multiFound bool
	for _, tk := range list.Tasks {
		if tk.Status != task.StatusPaused || tk.AutoResume {
			t.Fatalf("task %s = %+v, want paused + AutoResume=false", tk.ID, tk)
		}
		switch tk.URL {
		case directURL:
			directFound = true
			var m resolve.Media
			if err := json.Unmarshal(tk.Media, &m); err != nil {
				t.Fatalf("unmarshal direct media: %v", err)
			}
			st, ok := m.EffectiveStream()
			if !ok || st.Referer != "https://origin.example/p" {
				t.Fatalf("direct stream = %+v (ok=%v), want referer https://origin.example/p", st, ok)
			}
		case multiURL:
			multiFound = true
		}
	}
	if !directFound || !multiFound {
		t.Fatalf("expected both direct and multi tasks in GET /api/v1/tasks, got %+v", list.Tasks)
	}

	// 2. Invalid multi_stream / referer return HTTP 400
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{
			name: "invalid multi_stream",
			payload: map[string]any{
				"url":          directURL,
				"multi_stream": "bogus",
			},
		},
		{
			name: "invalid referer scheme",
			payload: map[string]any{
				"url":     directURL,
				"referer": "javascript:alert(1)",
			},
		},
		{
			name: "invalid referer ftp",
			payload: map[string]any{
				"url":     directURL,
				"referer": "ftp://origin.example/p",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := postTasks(tc.payload, http.StatusBadRequest)
			var errResp errorBody
			decodeResponse(t, rec, &errResp)
			if errResp.Error.Code != "invalid_input" {
				t.Fatalf("error response = %+v, want code=invalid_input", errResp)
			}
		})
	}
}

func TestPutSettingsPopulatesChannelAndHostScript(t *testing.T) {
	dir := t.TempDir()
	hostScript := filepath.Join(dir, "host.js")
	writeFixture(t, hostScript, "console.log('host');")
	cfg := config.Default()
	cfg.Download.OutDir = filepath.Join(dir, "out")
	a := app.New(app.Options{Config: cfg, StateDir: dir})
	defer a.Close()

	srv := New(Options{App: a, HostScript: hostScript})
	handler := srv.HandlerWithChannel(false, ChannelGateway)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(`{"resume_on_start":false}`))
	req.Header.Set("Content-Type", "application/json")
	w := serveRequest(t, handler, req, http.StatusOK)

	var view app.BootstrapView
	decodeResponse(t, w, &view)
	if view.Channel != ChannelGateway {
		t.Fatalf("PUT /api/v1/settings channel = %q, want %q", view.Channel, ChannelGateway)
	}
	if !view.HostScript {
		t.Fatal("PUT /api/v1/settings host_script = false, want true")
	}
}

func TestHLSSegmentCachedRangeAndHead(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	payload := append([]byte{0x47}, []byte("0123456789abcdef0123456789abcdef")...)
	var hits int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	client, err := transport.New(10 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Cache.HLSMaxGB = 1
	a := app.New(app.Options{Config: cfg, StateDir: t.TempDir(), Client: client})
	defer a.Close()

	handler := New(Options{App: a}).Handler(false)
	segURL := "/api/v1/hls/segment?url=" + url.QueryEscape(upstream.URL+"/chunk.ts")

	// First GET populates local cache.
	w1 := serveRequest(t, handler, httptest.NewRequest(http.MethodGet, segURL, nil), http.StatusOK)
	if w1.Body.String() != string(payload) {
		t.Fatalf("GET #1 body mismatch")
	}

	// Range GET hits local cache via http.ServeContent (206 Partial Content, zero extra upstream hit).
	rangeReq := httptest.NewRequest(http.MethodGet, segURL, nil)
	rangeReq.Header.Set("Range", "bytes=1-8")
	w2 := serveRequest(t, handler, rangeReq, http.StatusPartialContent)
	if got := w2.Body.String(); got != string(payload[1:9]) {
		t.Fatalf("Range body = %q, want %q", got, string(payload[1:9]))
	}
	if got := w2.Header().Get("Content-Range"); got != "bytes 1-8/33" {
		t.Fatalf("Content-Range = %q, want bytes 1-8/33", got)
	}
	if got := w2.Header().Get("Content-Type"); got != "video/mp2t" {
		t.Fatalf("Content-Type = %q, want video/mp2t", got)
	}

	// HEAD hits local cache and returns empty body with Content-Length.
	w3 := serveRequest(t, handler, httptest.NewRequest(http.MethodHead, segURL, nil), http.StatusOK)
	if w3.Body.Len() != 0 {
		t.Fatalf("HEAD body len = %d, want 0", w3.Body.Len())
	}
	if got := w3.Header().Get("Content-Length"); got != "33" {
		t.Fatalf("HEAD Content-Length = %q, want 33", got)
	}
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits)
	}
}
