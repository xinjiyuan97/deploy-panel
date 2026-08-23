package api

import (
	"net/http"

	"github.com/xinjiyuan97/deployment/internal/agent"
	"github.com/xinjiyuan97/deployment/internal/auth"
)

func (s *Server) handleAgentSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := agent.LoadSettings(r.Context(), s.store)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings.Redacted())
}

func (s *Server) handleSaveAgentSettings(w http.ResponseWriter, r *http.Request) {
	var req agent.Settings
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := agent.SaveSettings(r.Context(), s.store, req); err != nil {
		s.fail(w, err)
		return
	}
	// Never log the key, and never echo it back.
	s.audit(r, "agent.settings", req.Provider,
		"model="+req.Model+" allow_write="+boolStr(req.AllowWrite)+" allow_shell="+boolStr(req.AllowShell), true)

	saved, err := agent.LoadSettings(r.Context(), s.store)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved.Redacted())
}

// handleAgentChat is the SSE endpoint the chat component talks to. It never
// returns a JSON error once the stream has started — the transport is reading
// events, so failures are delivered as an `error` event instead.
func (s *Server) handleAgentChat(w http.ResponseWriter, r *http.Request) {
	var req agent.ChatRequest
	if err := decodeLenient(r, &req); err != nil {
		s.fail(w, err)
		return
	}

	emitter, err := agent.NewEmitter(w)
	if err != nil {
		s.fail(w, err)
		return
	}

	// The agent loop can outlive a slow tool; the request context is the right
	// lifetime, since it is cancelled when the browser disconnects.
	s.agent.Run(r.Context(), emitter, req, auth.Actor(r.Context()))
}

func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request) {
	conversations, err := s.store.ListConversations(r.Context(), queryInt(r, "limit", 100))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": conversations})
}

func (s *Server) handleGetConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conv, err := s.store.ConversationByID(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	messages, err := s.agent.UIMessages(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversation": conv, "messages": messages})
}

func (s *Server) handleDeleteConversation(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteConversation(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
