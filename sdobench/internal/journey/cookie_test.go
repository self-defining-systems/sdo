package journey

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// cookieApp keeps sessions in a cookie, like a web front-end: /login sets
// one, /me needs it and answers 500 when the session is unknown (as an app
// that lost its session store does), /cart creates an anonymous session per
// call and /cart/view shows what that session put in.
type cookieApp struct {
	mu       sync.Mutex
	sessions map[string]string // session -> item
	logins   int
	n        int
}

func (a *cookieApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	sid := ""
	if c, err := r.Cookie("md.sid"); err == nil {
		sid = c.Value
	}
	switch r.URL.Path {
	case "/login":
		a.logins++
		a.n++
		sid = fmt.Sprintf("s%%3Auser%d.sig", a.n)
		a.sessions[sid] = "user"
		http.SetCookie(w, &http.Cookie{Name: "md.sid", Value: sid, Path: "/", HttpOnly: true})
		fmt.Fprint(w, "Cookie is set")
	case "/me":
		if a.sessions[sid] != "user" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `{"name":"user"}`)
	case "/cart":
		a.n++
		sid = fmt.Sprintf("anon%d", a.n)
		a.sessions[sid] = r.URL.Query().Get("item")
		http.SetCookie(w, &http.Cookie{Name: "md.sid", Value: sid, Path: "/"})
		w.WriteHeader(http.StatusCreated)
	case "/cart/view":
		fmt.Fprintf(w, `[{"itemId":%q}]`, a.sessions[sid])
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

const cookieJourneys = `
login:
  request: {path: /login}
  capture: {sid: "cookie:md.sid"}
  header: {Cookie: "md.sid={{sid}}"}
  relogin_on: [401, 500]
journeys:
  - name: me
    request: {path: /me}
    expect: {status: [200], body_contains: [user]}
  - name: add
    write: true
    vars: {item: "{{uuid}}"}
    request: {method: POST, path: "/cart?item={{item}}", headers: {Cookie: "md.sid=new"}}
    expect: {status: [201]}
    capture: {cart: "cookie:md.sid"}
    readback:
      request: {path: /cart/view, headers: {Cookie: "md.sid={{cart}}"}}
      expect: {body_contains: ["{{item}}"]}
`

func TestCookieCaptureAndReloginOn(t *testing.T) {
	app := &cookieApp{sessions: map[string]string{}}
	srv := httptest.NewServer(app)
	defer srv.Close()
	spec, err := ParseSpec([]byte(cookieJourneys))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: srv.URL, RequestTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A counted number of flows, several at once, instead of a rate for a
	// stretch of time: how many a loaded host gets through (and whether it
	// falls behind the rate into the in-flight cap, which counts as Failed)
	// decides nothing.
	me, add := &c.spec.Journeys[0], &c.spec.Journeys[1]
	flows := func(workers, each int) {
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < each; i++ {
					c.doJourney(me)
					c.doJourney(add)
				}
			}()
		}
		wg.Wait()
	}
	flows(4, 5)
	// The session store loses every session: requests answer 500, the
	// checker logs in again and retries.
	app.mu.Lock()
	for k, v := range app.sessions {
		if v == "user" {
			delete(app.sessions, k)
		}
	}
	app.mu.Unlock()
	flows(8, 5)
	r := c.Results()
	if r.Failed != 0 || r.Wrong != 0 || r.OK != 120 || len(r.Confirmed) != 60 {
		t.Fatalf("results: ok=%d failed=%d wrong=%d confirmed=%d, want 120 ok and 60 confirmed", r.OK, r.Failed, r.Wrong, len(r.Confirmed))
	}
	v := c.Verify(context.Background())
	if v.Checked == 0 || v.Missing != 0 || v.Wrong != 0 {
		t.Fatalf("verify: %+v", v)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.logins < 2 {
		t.Fatalf("no re-login after the sessions were lost (%d logins)", app.logins)
	}
}

func TestCookieCaptureValidation(t *testing.T) {
	bad := strings.Replace(cookieJourneys, `"cookie:md.sid"}`+"\n  header", `"cookie:"}`+"\n  header", 1)
	if bad == cookieJourneys {
		t.Fatal("replacement did not apply")
	}
	if _, err := ParseSpec([]byte(bad)); err == nil {
		t.Fatal("cookie: without a name accepted")
	}
}
