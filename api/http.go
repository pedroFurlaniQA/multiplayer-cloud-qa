package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type server struct {
	st   *Store
	send func(context.Context, string) error
}

type apiError struct {
	status  int
	code    string
	message string
}

func (e apiError) Error() string { return e.message }

func fail(status int, code, message string) error { return apiError{status, code, message} }

var (
	errAuth    = fail(401, "unauthorized", "a valid access token is required")
	errMissing = fail(404, "not_found", "no such resource")
	nameRule   = regexp.MustCompile(`^[A-Za-z0-9_-]{3,16}$`)
	idRule     = regexp.MustCompile(`^[a-f0-9]{24}$`)
)

type handler func(w http.ResponseWriter, r *http.Request) error

func newHandler(st *Store, send func(context.Context, string) error) http.Handler {
	a := &server{st, send}
	mux := http.NewServeMux()
	route := func(p string, h handler) {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			err := h(w, r)
			if err == nil {
				return
			}
			if errors.Is(err, errNotFound) {
				err = errMissing
			}
			var e apiError
			if !errors.As(err, &e) {
				slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
				e = apiError{503, "unavailable", "try again shortly"}
				w.Header().Set("Retry-After", "1")
			}
			reply(w, e.status, map[string]any{"error": map[string]string{"code": e.code, "message": e.message}})
		})
	}
	route("GET /healthz", func(w http.ResponseWriter, r *http.Request) error {
		return reply(w, 200, map[string]string{"status": "ok"})
	})
	route("POST /v1/players", a.register)
	route("POST /v1/tokens", a.login)
	route("GET /v1/players/me", a.user(a.me))
	route("POST /v1/queue", a.user(a.join))
	route("DELETE /v1/queue", a.user(a.leave))
	route("GET /v1/tickets/{id}", a.user(a.getTicket))
	route("GET /v1/matches/{id}", a.user(a.getMatch))
	route("GET /v1/leaderboard", a.leaderboard)
	route("PUT /internal/v1/servers/{id}", a.gameServer(a.heartbeat))
	route("POST /internal/v1/results", a.gameServer(a.result))
	route("GET /internal/v1/fleet", a.gameServer(a.fleet))
	return mux
}

func reply(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
	return nil
}

func read(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(&struct{}{}) != io.EOF {
		return fail(400, "bad_request", "the body must be one JSON object with the documented fields")
	}
	return nil
}

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func hash(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(hash(a)), []byte(hash(b))) == 1 }

func (a *server) user(next func(http.ResponseWriter, *http.Request, Claims) error) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			return errAuth
		}
		c, err := verifyToken([]byte(a.st.cfg.SigningKey), tok, "access", time.Now())
		if err != nil {
			return errAuth
		}
		return next(w, r, c)
	}
}

func (a *server) gameServer(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if !same(r.Header.Get("X-Server-Key"), a.st.cfg.ServerKey) && !fault("open_results") {
			return fail(403, "forbidden", "only game servers may call this")
		}
		return next(w, r)
	}
}

func (a *server) register(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name string `json:"name"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	if !nameRule.MatchString(in.Name) {
		return fail(422, "invalid_name", "name must be 3 to 16 letters, digits, _ or -")
	}
	// The secret is 192 random bits, so a plain hash is enough; a slow
	// password hash protects secrets that people choose.
	secret := newID() + newID()
	p := Player{ID: newID(), Name: in.Name, SecretHash: hash(secret)}
	if err := a.st.createPlayer(r.Context(), p); err != nil {
		return err
	}
	return reply(w, 201, map[string]string{"player_id": p.ID, "secret": secret})
}

func (a *server) login(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Player string `json:"player_id"`
		Secret string `json:"secret"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	denied := fail(401, "bad_credentials", "player_id or secret is wrong")
	if !idRule.MatchString(in.Player) {
		return denied
	}
	p, err := a.st.player(r.Context(), in.Player)
	if errors.Is(err, errNotFound) {
		return denied
	} else if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(p.SecretHash), []byte(hash(in.Secret))) != 1 {
		return denied
	}
	ttl := a.st.cfg.AccessTTL
	tok := signToken([]byte(a.st.cfg.SigningKey), Claims{Typ: "access", Sub: p.ID, Name: p.Name, Exp: time.Now().Add(ttl).Unix()})
	return reply(w, 200, map[string]any{"access_token": tok, "expires_in": int(ttl.Seconds())})
}

func public(p Player) map[string]any {
	return map[string]any{"player_id": p.ID, "name": p.Name, "points": p.Points,
		"wins": p.Wins, "draws": p.Draws, "losses": p.Losses}
}

func (a *server) me(w http.ResponseWriter, r *http.Request, c Claims) error {
	p, err := a.st.player(r.Context(), c.Sub)
	if err != nil {
		return err
	}
	return reply(w, 200, public(p))
}

func (a *server) leaderboard(w http.ResponseWriter, r *http.Request) error {
	limit := 10
	if q := r.URL.Query(); q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > 100 {
			return fail(400, "bad_request", "limit must be between 1 and 100")
		}
		limit = n
	}
	top, err := a.st.leaderboard(r.Context(), int32(limit))
	if err != nil {
		return err
	}
	out := make([]map[string]any, len(top))
	for i, p := range top {
		out[i] = public(p)
	}
	return reply(w, 200, map[string]any{"players": out})
}

func (a *server) join(w http.ResponseWriter, r *http.Request, c Claims) error {
	t, err := a.st.enqueue(r.Context(), c.Sub, c.Name)
	if err != nil {
		return err
	}
	return a.showTicket(w, r, t, 202)
}

func (a *server) leave(w http.ResponseWriter, r *http.Request, c Claims) error {
	if err := a.st.leaveQueue(r.Context(), c.Sub); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

func (a *server) getTicket(w http.ResponseWriter, r *http.Request, c Claims) error {
	id := r.PathValue("id")
	if !idRule.MatchString(id) {
		return errMissing
	}
	t, err := a.st.ticket(r.Context(), id)
	if err != nil {
		return err
	}
	// Someone else's ticket carries a join token for their seat. Answer 404,
	// not 403, so the reply does not confirm that the ticket exists.
	if t.Player != c.Sub && !fault("ticket_leak") {
		return errMissing
	}
	return a.showTicket(w, r, t, 200)
}

func (a *server) showTicket(w http.ResponseWriter, r *http.Request, t Ticket, status int) error {
	if t.Status == "waiting" {
		if err := a.st.touch(r.Context(), t.Player); err != nil {
			return err
		}
		if err := a.st.tryMatch(r.Context(), t); err != nil {
			return err
		}
		var err error
		if t, err = a.st.ticket(r.Context(), t.ID); err != nil {
			return err
		}
	}
	out := map[string]any{"ticket_id": t.ID, "status": t.Status}
	if t.Status == "matched" {
		out["match_id"], out["server"], out["seat"] = t.Match, t.Addr, t.Seat
		out["join_token"] = signToken([]byte(a.st.cfg.JoinKey), Claims{Typ: "join", Sub: t.Player, Name: t.Name,
			Match: t.Match, Seat: t.Seat, Exp: time.Now().Add(a.st.cfg.JoinTTL).Unix()})
	}
	return reply(w, status, out)
}

func (a *server) getMatch(w http.ResponseWriter, r *http.Request, _ Claims) error {
	id := r.PathValue("id")
	if !idRule.MatchString(id) {
		return errMissing
	}
	m, err := a.st.match(r.Context(), id)
	if err != nil {
		return err
	}
	out := map[string]any{"match_id": m.ID, "status": m.Status, "players": m.Players, "server_id": m.Server}
	if m.Status == "finished" {
		out["scores"] = m.Scores
		if m.Winner != "" {
			out["winner"] = m.Winner
		}
	}
	if m.Reason != "" {
		out["reason"] = m.Reason
	}
	return reply(w, 200, out)
}

func (a *server) heartbeat(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Addr     string  `json:"addr"`
		Capacity int     `json:"capacity"`
		Draining bool    `json:"draining"`
		TickP99  float64 `json:"tick_p99_ms"`
		Peers    int     `json:"peers"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	id := r.PathValue("id")
	if !idRule.MatchString(id) || in.Addr == "" || in.Capacity < 1 {
		return fail(422, "invalid_server", "id, addr and capacity are required")
	}
	n, err := a.st.heartbeat(r.Context(), Server{ID: id, Addr: in.Addr, Capacity: in.Capacity,
		Draining: in.Draining, TickP99: in.TickP99, Peers: in.Peers})
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]int{"active": n})
}

func (a *server) result(w http.ResponseWriter, r *http.Request) error {
	var in Result
	if err := read(r, &in); err != nil {
		return err
	}
	bad := !idRule.MatchString(in.Match) || !idRule.MatchString(in.Server) || len(in.Scores) < 1 || len(in.Scores) > 2
	for _, v := range in.Scores {
		bad = bad || v < 0 || v > 10000
	}
	if bad {
		return fail(422, "invalid_result", "match_id, server_id and one or two scores are required")
	}
	body, _ := json.Marshal(in)
	if err := a.send(r.Context(), string(body)); err != nil {
		return err
	}
	return reply(w, 202, map[string]string{"status": "queued"})
}

func (a *server) fleet(w http.ResponseWriter, r *http.Request) error {
	var all []Server
	if err := a.st.queryAll(r.Context(), "SERVERS", &all); err != nil {
		return err
	}
	out := []map[string]any{}
	for _, v := range all {
		out = append(out, map[string]any{"server_id": v.ID, "addr": v.Addr, "capacity": v.Capacity,
			"active": v.Active, "peers": v.Peers, "draining": v.Draining, "tick_p99_ms": v.TickP99,
			"alive": time.Since(time.UnixMilli(v.Seen)) < a.st.cfg.ServerTimeout})
	}
	return reply(w, 200, map[string]any{"servers": out})
}
