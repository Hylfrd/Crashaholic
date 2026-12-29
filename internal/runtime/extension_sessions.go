package runtime

import (
	"context"
	"crypto/sha256"
	"os"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/toolmcp"
)

// The scheduler runs one turn per session. Only idle connections are shared
// with the runtime: discovery and tool calls never hold the runtime lock.
type sessionExtensions map[string]*sessionExtension

type sessionExtension struct {
	key    [32]byte
	tools  []tool.CoreTool
	life   context.Context
	cancel context.CancelFunc
}

type idleExtensions struct {
	challenge string
	clients   sessionExtensions
	timer     *time.Timer
}

func (clients sessionExtensions) stop() {
	for _, client := range clients {
		client.cancel()
	}
}

// Only per-turn servers return cleanup. The caller stops any entries left
// in previous (removed registrations), and parks retained at the turn end.
func (r *Runtime) openExtension(ctx context.Context, s project.Session, server toolmcp.Server, lifetime string, previous, retained sessionExtensions) ([]tool.CoreTool, func(), error) {
	old := previous[server.Name]
	delete(previous, server.Name)
	if lifetime != "session" {
		if old != nil {
			old.cancel()
		}
		return toolmcp.OpenWithDisconnectRunner(ctx, server, s.WorkDir, nil, r.environmentRunner(s))
	}
	// Compare the resolved command, methods, arguments, work directory and
	// token without storing an additional plaintext copy of the credential.
	key := sha256.Sum256([]byte(marshal([]any{s.WorkDir, server, os.Getenv(server.TokenEnv)})))
	if old != nil {
		if old.key == key && old.life.Err() == nil {
			retained[server.Name] = old
			return old.tools, nil, nil
		}
		old.cancel()
	}
	life, cancel := context.WithCancel(r.ctx)
	abort := context.AfterFunc(ctx, cancel)
	tools, close, err := toolmcp.OpenWithDisconnectRunner(life, server, s.WorkDir, cancel, r.environmentRunner(s))
	abort()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	// Reap outside r.mu on disconnect, idle expiry, cancellation or shutdown.
	r.wg.Add(1)
	context.AfterFunc(life, func() {
		defer r.wg.Done()
		close()
	})
	retained[server.Name] = &sessionExtension{key: key, tools: tools, life: life, cancel: cancel}
	return tools, nil, nil
}

func (r *Runtime) takeIdleMCP(id string) sessionExtensions {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slot := r.idleMCP[id]; slot != nil {
		delete(r.idleMCP, id)
		slot.timer.Stop()
		return slot.clients
	}
	return nil
}

func (r *Runtime) parkMCP(ctx context.Context, s project.Session, clients sessionExtensions, ttl time.Duration) {
	if len(clients) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil || r.ctx.Err() != nil {
		clients.stop()
		return
	}
	if r.idleMCP == nil {
		r.idleMCP = make(map[string]*idleExtensions)
	}
	slot := &idleExtensions{challenge: s.ChallengeID, clients: clients}
	r.idleMCP[s.ID] = slot
	slot.timer = time.AfterFunc(ttl, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.idleMCP[s.ID] == slot {
			delete(r.idleMCP, s.ID)
			clients.stop()
		}
	})
}

// Caller holds r.mu. Active turns discard their own clients on cancellation.
func (r *Runtime) stopIdleMCP(challenge, session string) {
	for id, slot := range r.idleMCP {
		if (challenge == "" || slot.challenge == challenge) && (session == "" || id == session) {
			delete(r.idleMCP, id)
			slot.timer.Stop()
			slot.clients.stop()
		}
	}
}
