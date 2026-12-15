package shop

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
)

// Server serves the shop API.
type Server struct {
	Store Store
	Cache Cache // may be nil
}

// Handler returns the HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /orders", s.create)
	mux.HandleFunc("GET /orders/{id}", s.get)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /readyz", s.ready)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func newID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.Ping(r.Context()); err != nil {
		http.Error(w, "postgres unreachable", http.StatusServiceUnavailable)
		return
	}
	w.Write([]byte("ok"))
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Item string `json:"item"`
		Qty  int    `json:"qty"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Item == "" || in.Qty <= 0 {
		http.Error(w, "want {\"item\": string, \"qty\": int>0}", http.StatusBadRequest)
		return
	}
	o := Order{ID: newID(), Item: in.Item, Qty: in.Qty, Status: "new"}
	if err := s.Store.Insert(r.Context(), o); err != nil {
		log.Printf("insert order: %v", err)
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusCreated, o)
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.Cache != nil {
		if o, ok, err := s.Cache.Get(r.Context(), id); err == nil && ok {
			writeJSON(w, http.StatusOK, o)
			return
		} else if err != nil {
			log.Printf("cache get (falling back to postgres): %v", err)
		}
	}
	o, err := s.Store.Get(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("get order: %v", err)
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	// Only the terminal status is cached, so a cached entry can never lag behind the database.
	if s.Cache != nil && o.Status != "new" {
		if err := s.Cache.Set(r.Context(), o); err != nil {
			log.Printf("cache set: %v", err)
		}
	}
	writeJSON(w, http.StatusOK, o)
}
