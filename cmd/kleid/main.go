// Command kleid serves Klei Entertainment's own online stack for the Switch titles that use it —
// today Don't Starve Together (010090100E334000).
//
// DST reaches no Nintendo online service at all beyond the BAAS account it is already logged into.
// Everything else is Klei's own HTTPS REST, on three tiers:
//
//	login.kleientertainment.com   /login/LoginViaSwitch — the console's BAAS id_token in, a Klei
//	                              user (KU_xxxxxxxx) and an opaque session token back
//	lobby-v2-cdn.klei.com         the region list and the per-region, per-platform server listings
//	lobby-v2-<region>.klei.com    /lobby/read|write|update|keepAlive|delete — the server browser
//
// Gameplay itself never comes here: DST connects the joining player straight to the host over UDP.
//
// Plain HTTP inside the pod network; Traefik terminates the guest's TLS for these names and
// forwards the stream, the same arrangement as servers/t17 and the Among Us front.
//
// The wire contract was read out of the Switch build's own executable (v1.29.0) rather than
// guessed — see docs/protocol.md, and keep that file in step with this code.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	emit "github.com/openpak/rewards-emit"
	"openpak/klei/internal/httplog"
)

var (
	addr        = flag.String("addr", ":22640", "HTTP listen address (Traefik terminates TLS in front)")
	healthAddr  = flag.String("health-addr", ":22641", "health listen address")
	tokenSecret = flag.String("token-secret", os.Getenv("KLEI_TOKEN_SECRET"),
		"HMAC secret the session token is derived with; empty means one random per boot")
)

func main() {
	listeners := newHTTPGroup()
	defer listeners.stop()
	flag.Parse()
	s := newServer(newIdentityClient(), *tokenSecret)
	s.links = newLinksFromEnv()
	s.inv = newRewardsInventory()
	ctx := listeners.ctx
	rw := emit.FromEnv("klei")
	sess := emit.NewSessions(rw, sessionMetric, 0)
	s.milestones = newDSTRewardsTracker(rw, 0)
	s.startStore(ctx, os.Getenv("KLEI_DATABASE_URL"), sess)
	s.runSessions(ctx, sess, 20*time.Second)
	if s.inv != nil && itemsMode() == "rewards" {
		go s.inv.follow(ctx)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.route)
	{
		h := http.NewServeMux()
		h.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, 200, map[string]any{"status": "ok"})
		})
		h.HandleFunc("/internal/accounts/", eraseHandler("klei", s.Erase))
		log.Printf("[klei] health on %s", *healthAddr)
		listeners.listen(&http.Server{Addr: *healthAddr, Handler: h})
	}

	log.Printf("[klei] serving login and lobby-v2 on %s", *addr)
	listeners.listen(&http.Server{Addr: *addr, Handler: httplog.Middleware(mux)})
	listeners.wait()
	flush, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	rw.Close(flush)
}

type server struct {
	ids        identityClient
	secret     []byte
	names      nameStore
	versions   versionStore
	lobbies    lobbyStore
	baas       baasStore
	kv         kvStore
	inv        *rewardsInventory // the players' DST cosmetics from Rewards; nil without REWARDS_EVENTS_URL/KEY
	clock      clockSaver
	milestones *dstRewardsTracker
	links      switchLinks  // account core, read-only (erasure); nil when not configured
	eraser     eraseBacking // Postgres side of erasure; nil without a database
}

// route dispatches on path first and hostname second. The three tiers arrive on one port behind
// Traefik, and their paths do not collide, so the host only has to separate the two lobby tiers.
func (s *server) route(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	switch {
	case strings.HasPrefix(r.URL.Path, "/login/"):
		s.login(w, r)
	case strings.HasPrefix(r.URL.Path, "/lobby/"):
		s.lobby(w, r)
	case strings.HasPrefix(host, "lobby-v2-cdn."):
		s.cdn(w, r)
	case strings.HasPrefix(host, "items.") && s.items(w, r):
	default:
		// Every unhandled request is a finding: this stack was recovered from one title, and the
		// next name or path a guest asks for is how the next one gets added. Log the body too --
		// the request is the specification for the handler that has to answer it, and a guest
		// rarely asks twice.
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		// Bodies and query strings go through the redactor: this tier is where the item server's
		// ClientToken arrives, and a session token in a log is a session anyone can borrow.
		q := ""
		if r.URL.RawQuery != "" {
			vals, _ := url.ParseQuery(r.URL.RawQuery)
			q = "?" + redactQuery(vals)
		}
		log.Printf("[klei] !! unhandled %s %s%s%s body=%s", r.Method, host, logPath(r.URL.Path), q, redactBody(body))
		writeJSON(w, 404, map[string]any{"error": "not found"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
