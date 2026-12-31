package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"boxfork/internal/client"
	"boxfork/internal/sandbox"
	"boxfork/internal/tools"
)

// execStreamer is a Backend whose daemon can run a command over its stream,
// which carries an empty line each beat of silence. The Go client of the
// HTTP API has it.
type execStreamer interface {
	ExecStream(context.Context, string, client.ExecOptions, func(client.Event)) (client.Event, error)
}

// fileWriter is a Backend that writes a file of a sandbox directly. The
// stream path uses it for output that was too long to show whole.
type fileWriter interface {
	WriteFile(ctx context.Context, id, path string, mode uint32, body io.Reader) (int64, error)
}

// callTool sends a tool call to the daemon. sandbox_exec uses the stream of
// POST /v1/sandboxes/{id}/exec with the beat header, so that three beats
// without a byte end the wait with daemon_unreachable instead of no answer.
// A daemon of 0.4.1 or earlier sends no beats; the stream then keeps the
// wait it had.
func (s *Session) callTool(ctx context.Context, name string, args []byte) (tools.Result, error) {
	if name == "sandbox_exec" {
		if st, ok := s.Backend.(execStreamer); ok {
			return s.execStream(ctx, st, args)
		}
	}
	return s.Backend.CallTool(ctx, name, args)
}

func (s *Session) execStream(ctx context.Context, st execStreamer, args []byte) (tools.Result, error) {
	c, bad := tools.ParseExec(args)
	if bad != nil {
		return *bad, nil
	}
	if c.Background {
		res, err := streamExec(ctx, st, c.SandboxID, client.ExecOptions{Argv: c.Argv, Cwd: c.Cwd, TimeoutSeconds: 30})
		if err != nil {
			if ctx.Err() != nil {
				return tools.Result{}, ctx.Err()
			}
			return execFailure(err), nil
		}
		return tools.BackgroundResult(c, res), nil
	}
	res, err := streamExec(ctx, st, c.SandboxID, client.ExecOptions{Cmd: c.Command, Cwd: c.Cwd, TimeoutSeconds: c.Timeout.Seconds()})
	if err != nil {
		if ctx.Err() != nil {
			return tools.Result{}, ctx.Err()
		}
		return execFailure(err), nil
	}
	return tools.ExecResult(c, res, func(path, text string) error {
		if fw, ok := s.Backend.(fileWriter); ok {
			_, err := fw.WriteFile(ctx, c.SandboxID, path, 0o644, strings.NewReader(text))
			return err
		}
		raw, err := json.Marshal(map[string]any{"sandbox_id": c.SandboxID, "path": path, "content": text})
		if err != nil {
			return err
		}
		res, err := s.Backend.CallTool(ctx, "sandbox_write_file", raw)
		if err != nil {
			return err
		}
		if res.IsError {
			return errors.New(res.Text)
		}
		return nil
	}), nil
}

// streamExec runs one command on the stream and keeps what it printed, up to
// the limit that the daemon's tool call keeps.
func streamExec(ctx context.Context, st execStreamer, id string, opts client.ExecOptions) (sandbox.Result, error) {
	var out, errOut bytes.Buffer
	truncated := false
	add := func(dst *bytes.Buffer, data []byte) {
		room := tools.CaptureBytes - dst.Len()
		if len(data) > room {
			truncated = true
			data = data[:max(room, 0)]
		}
		dst.Write(data)
	}
	exit, err := st.ExecStream(ctx, id, opts, func(ev client.Event) {
		switch ev.Type {
		case "started":
			markCallStarted(ctx)
		case "stdout":
			add(&out, ev.Data)
		case "stderr":
			add(&errOut, ev.Data)
		}
	})
	if err != nil {
		return sandbox.Result{}, err
	}
	res := sandbox.Result{
		Stdout:    strings.ToValidUTF8(out.String(), string(utf8.RuneError)),
		Stderr:    strings.ToValidUTF8(errOut.String(), string(utf8.RuneError)),
		Signal:    exit.Signal,
		TimedOut:  exit.TimedOut,
		Error:     exit.Error,
		Truncated: truncated,
	}
	if exit.ExitCode != nil {
		res.ExitCode = *exit.ExitCode
	}
	return res, nil
}

// execFailure turns a failed streamed command into the result that the
// daemon's tool call would have given, with daemon_unreachable for a daemon
// that sent no byte for three beats.
func execFailure(err error) tools.Result {
	var silent *client.DaemonSilentError
	if errors.As(err, &silent) {
		return tools.Result{Text: err.Error(), IsError: true, Code: "daemon_unreachable"}
	}
	var ce *client.Error
	if errors.As(err, &ce) {
		switch ce.Code {
		case "sandbox_not_found":
			return tools.Explain(sandbox.ErrNotFound)
		case "sandbox_reset":
			return tools.Explain(sandbox.ErrReset)
		case "sandbox_paused":
			return tools.Explain(sandbox.ErrPaused)
		case "invalid_request":
			return tools.Explain(&sandbox.InvalidError{Msg: ce.Message})
		}
	}
	return refused(err)
}
