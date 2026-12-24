package api

import (
	"net/http"
	"strings"

	"golang.zx2c4.com/wireguard/src/core/wire"
)

const maxSudoPassword = 512

// handleNginxSudo forwards an operator password to one card so an agent that
// runs without root can elevate itself (sudo -S) and keep it in memory for the
// nginx work that already failed on privileges. The password is never stored:
// it goes straight through the control channel to that one agent.
func (s *Server) handleNginxSudo(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ID       string `json:"id"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id required"})
		return
	}
	if body.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "密码为空"})
		return
	}
	if len(body.Password) > maxSudoPassword {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "密码过长"})
		return
	}
	ack, err := s.hub.RequestSudo(id, wire.SudoCmd{Password: body.Password})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if !ack.OK {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": ack.Message})
		return
	}
	// The card may have come back as a root process (the agent restarts itself to
	// keep the privilege), so hand it the pending spec again instead of waiting
	// for the next edit.
	s.pushAll()
	writeJSON(w, http.StatusOK, map[string]string{"message": ack.Message})
}
