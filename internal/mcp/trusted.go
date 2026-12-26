package mcp

// The trusted level runs a sandbox without gVisor. The person who starts the
// session gives it, not the model: without Session.AllowTrusted the session
// does not offer the argument isolation, does not make a trusted sandbox,
// and does not run code in a trusted sandbox or copy one. This is a rule for
// the model, not a wall: a program with the API key can still ask the daemon.

import (
	"context"
	"encoding/json"
	"fmt"

	"boxfork/internal/sandbox"
	"boxfork/internal/tools"
)

const trustedFlag = "--allow-trusted of boxfork mcp"

// TrustedCreateRefused is the answer to a sandbox_create that asks for an
// isolation level other than gVisor in a session without AllowTrusted.
const TrustedCreateRefused = "This session does not offer trusted sandboxes: a trusted sandbox runs without gVisor. " +
	"The person who starts the session turns them on with " + trustedFlag + ". " +
	"Leave isolation out: the sandbox then has the host's own isolation."

// TrustedUseRefused is the answer to a call that would run code in a trusted
// sandbox or copy it, in a session without AllowTrusted.
const TrustedUseRefused = "Sandbox %s is a trusted sandbox, which runs without gVisor, and this session does not run code in it or copy it. " +
	"The person who starts the session permits that with " + trustedFlag + "."

// onTrusted are the tools that run code in a sandbox, or make a new
// container with its level.
var onTrusted = map[string]bool{"sandbox_exec": true, "sandbox_write_file": true, "sandbox_fork": true, "sandbox_reset": true}

// plain is the level the session records for a sandbox it knows is not
// trusted.
const plain = "plain"

// offered is the tool list as the session gives it to the agent.
func (s *Session) offered() []tools.Tool {
	list := tools.List()
	if s.AllowTrusted {
		return list
	}
	for i, t := range list {
		props, _ := t.InputSchema["properties"].(map[string]any)
		if _, ok := props["isolation"]; !ok {
			continue
		}
		// A copy: the list of the tools package is shared.
		cut := map[string]any{}
		for k, v := range props {
			if k != "isolation" {
				cut[k] = v
			}
		}
		schema := map[string]any{}
		for k, v := range t.InputSchema {
			schema[k] = v
		}
		schema["properties"] = cut
		list[i].InputSchema = schema
	}
	return list
}

func notPermitted(text string) *tools.Result {
	return &tools.Result{IsError: true, Code: "not_permitted", Text: text}
}

// trusted refuses a call that would make a trusted sandbox, or run code in
// or copy one, unless the session permits it. It comes after guard, so that
// a sandbox of another session is not found before anything is said of it.
func (s *Session) trusted(ctx context.Context, tool string, f map[string]json.RawMessage) *tools.Result {
	if s.AllowTrusted {
		return nil
	}
	if tool == "sandbox_create" {
		raw, given := f["isolation"]
		if !given {
			return nil
		}
		var level string
		if json.Unmarshal(raw, &level) != nil || level != sandbox.IsolationGVisor {
			return notPermitted(TrustedCreateRefused)
		}
		return nil
	}
	id := text(f["sandbox_id"])
	if !onTrusted[tool] || id == "" {
		return nil
	}
	level, failure := s.level(ctx, id)
	if failure != nil {
		return failure
	}
	if level == sandbox.IsolationTrusted {
		return notPermitted(fmt.Sprintf(TrustedUseRefused, id))
	}
	return nil
}

// level is the isolation of a sandbox, asked of the daemon once: a sandbox
// keeps its level. A sandbox that does not exist has none, and the call goes
// on to get the daemon's answer for it.
func (s *Session) level(ctx context.Context, id string) (string, *tools.Result) {
	s.mu.Lock()
	level, known := s.levels[id]
	s.mu.Unlock()
	if known {
		return level, nil
	}
	sb, err := s.Backend.Get(ctx, id)
	if notFound(err) {
		return "", nil
	}
	if err != nil {
		r := refused(err)
		return "", &r
	}
	s.noteLevel(id, sb.Isolation)
	return sb.Isolation, nil
}

func (s *Session) noteLevel(id, level string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.levels == nil {
		s.levels = map[string]string{}
	}
	s.levels[id] = level
}

// madePlain records the sandboxes that a call of a session without
// AllowTrusted made: none of them is trusted, as the session refuses each
// call that would make one.
func (s *Session) madePlain(created []string) {
	if s.AllowTrusted {
		return
	}
	for _, id := range created {
		s.noteLevel(id, plain)
	}
}
