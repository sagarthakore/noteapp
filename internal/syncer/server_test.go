package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sagarthakore/noteapp/internal/joplin"
)

// The tests run against fakeServer. With NOTEAPP_TEST_SERVER set they run
// against a real Joplin Server instead, creating an account per test, so use
// a throwaway one with the default admin login:
//
//	docker run --rm -p 127.0.0.1:22399:22300 -e APP_BASE_URL=http://localhost:22399 joplin/server
//	NOTEAPP_TEST_SERVER=http://localhost:22399 go test ./internal/syncer

const testInfo = `{"version":3,"e2ee":{"value":false,"updatedTime":0},"appMinVersion":"3.7.0"}`

// account is one test's account on the server.
type account struct {
	t          *testing.T
	url, email string
	session    string
	fake       *fakeServer // nil when real
}

const testPassword = "correct-horse-battery-7"

// ownAddress puts a proxy in front of the server that makes each test look
// like a different computer, because logins are limited to 10 a minute each.
func ownAddress(t *testing.T, server string) string {
	target, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	b := []byte(joplin.NewID())
	ip := fmt.Sprintf("10.%d.%d.%d", b[0], b[1], b[2])
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Header.Set("X-Real-IP", ip)
	}}
	srv := httptest.NewServer(proxy)
	t.Cleanup(srv.Close)
	return srv.URL
}

func newAccount(t *testing.T) *account {
	t.Helper()
	t.Parallel()
	a := &account{t: t, email: "admin@localhost"}
	if a.url = os.Getenv("NOTEAPP_TEST_SERVER"); a.url == "" {
		a.fake = &fakeServer{files: map[string]string{}}
		srv := httptest.NewServer(a.fake)
		t.Cleanup(srv.Close)
		a.url = srv.URL
	} else {
		if u, err := url.Parse(a.url); err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") {
			t.Fatal("NOTEAPP_TEST_SERVER must be a throwaway server on this computer")
		}
		a.url = ownAddress(t, a.url)
		email := "test-" + joplin.NewID() + "@example.com"
		var user struct{ ID string }
		admin := adminSession(t, a.url)
		if err := json.Unmarshal([]byte(a.raw(admin, "POST", "api/users", `{"email":"`+email+`","full_name":"test"}`)), &user); err != nil {
			t.Fatal(err)
		}
		a.raw(admin, "PATCH", "api/users/"+user.ID, `{"password":"`+testPassword+`","must_set_password":0,"email_confirmed":1}`)
		a.email = email
	}
	a.put("info.json", testInfo)
	return a
}

var (
	adminOnce sync.Once
	adminID   string
)

func adminSession(t *testing.T, base string) string {
	adminOnce.Do(func() { adminID = login(t, base, "admin@localhost", "admin") })
	return adminID
}

func login(t *testing.T, base, email, password string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	resp, err := http.Post(base+"/api/sessions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var s struct{ ID string }
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil || s.ID == "" {
		t.Fatalf("login as %s: HTTP %d, %v", email, resp.StatusCode, err)
	}
	return s.ID
}

func (a *account) raw(session, method, path, body string) string {
	a.t.Helper()
	req, _ := http.NewRequest(method, a.url+"/"+path, strings.NewReader(body))
	req.Header.Set("X-API-AUTH", session)
	if method != "PUT" {
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		a.t.Fatalf("%s %s: HTTP %d %s", method, path, resp.StatusCode, data)
	}
	return string(data)
}

func (a *account) client() *joplin.Client {
	return joplin.NewClient(a.url, a.email, testPassword, joplin.Options{})
}

// put writes a file the way another app would.
func (a *account) put(name, content string) {
	a.t.Helper()
	if a.session == "" {
		a.session = login(a.t, a.url, a.email, testPassword)
	}
	a.raw(a.session, "PUT", "api/items/root:/"+name+":/content", content)
}

func (a *account) items() map[string]*joplin.Item {
	a.t.Helper()
	c, out, cursor := a.client(), map[string]*joplin.Item{}, ""
	for {
		d, err := c.Delta(context.Background(), cursor)
		if err != nil {
			a.t.Fatal(err)
		}
		for _, ch := range d.Items {
			m := itemName.FindStringSubmatch(ch.Name)
			if m == nil {
				continue
			}
			it, err := c.GetItem(context.Background(), m[1])
			if joplin.IsNotFound(err) {
				delete(out, m[1])
				continue
			}
			if err != nil {
				a.t.Fatal(err)
			}
			out[m[1]] = it
		}
		if cursor = d.Cursor; !d.HasMore {
			return out
		}
	}
}

// fakeServer mimics the parts of Joplin Server the app uses.
type fakeServer struct {
	mu       sync.Mutex
	files    map[string]string
	changes  []joplin.Change
	sessions int
	expired  bool   // reject the current session once
	onPut    func() // runs after an upload, before it is answered
	noCursor bool   // forget every cursor
	noDelete bool   // refuse deletions
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, code, msg string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "code": code})
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/api/sessions" {
		f.sessions++
		_ = json.NewEncoder(w).Encode(map[string]string{"id": fmt.Sprint("s", f.sessions)})
		return
	}
	if f.expired {
		f.expired = false
		fail(403, "", "Your session has expired. Please login again.")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/items/root:/")
	if path == ":/delta" {
		start := 0
		if c := r.URL.Query().Get("cursor"); c != "" {
			if f.noCursor {
				f.noCursor = false
				fail(400, "resyncRequired", "cursor")
				return
			}
			_, _ = fmt.Sscan(c, &start)
		}
		end := min(start+3, len(f.changes)) // tiny pages, to exercise paging
		d := joplin.Delta{Cursor: fmt.Sprint(end), HasMore: end < len(f.changes), Items: []joplin.Change{}}
		for _, c := range f.changes[start:end] {
			if _, ok := f.files[c.Name]; ok || c.Type == joplin.ChangeDelete {
				d.Items = append(d.Items, c)
			}
		}
		_ = json.NewEncoder(w).Encode(d)
		return
	}
	name, _, _ := strings.Cut(path, ":")
	_, exists := f.files[name]
	switch r.Method {
	case "GET":
		if !exists {
			fail(404, "", "Not found: "+name)
			return
		}
		_, _ = io.WriteString(w, f.files[name])
	case "PUT":
		f.files[name] = string(body)
		if itemName.MatchString(name) {
			it, err := joplin.Parse(string(body))
			if err != nil {
				fail(400, "", err.Error())
				return
			}
			typ := 2
			if !exists {
				typ = 1
			}
			f.changes = append(f.changes, joplin.Change{Name: name, Type: typ, Updated: it.Updated()})
		}
		if hook := f.onPut; hook != nil {
			f.onPut = nil
			hook()
		}
		_, _ = io.WriteString(w, "{}")
	case "DELETE":
		if f.noDelete {
			fail(403, "", "user has no access to this share")
			return
		}
		if !exists {
			fail(404, "", "Not found: "+name)
			return
		}
		delete(f.files, name)
		f.changes = append(f.changes, joplin.Change{Name: name, Type: joplin.ChangeDelete})
	}
}
