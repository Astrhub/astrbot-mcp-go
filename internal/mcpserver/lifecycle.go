package mcpserver

import (
	"context"
	"errors"
	"fmt"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

var errSuperseded = errors.New("connection change superseded by a newer request")

type connectionChange struct {
	cancel     context.CancelCauseFunc
	done       chan struct{}
	connection *connection
	err        error
	mode       capability.Mode
	modeEpoch  uint64
	reason     string
}

type changeAction func(context.Context, map[string]any) (any, error)

// change serializes process side effects; a newer explicit choice cancels any earlier handshake.
func (r *Runtime) change(ctx context.Context, lazy bool, reason string, args map[string]any, action changeAction) (any, *connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var mode capability.Mode
	if raw := engine.ArgString(args, "capability_mode", ""); reason != "" && raw != "" {
		var err error
		mode, err = capability.ParseMode(raw)
		if err != nil {
			return nil, nil, err
		}
		if capability.Rank(mode) > capability.Rank(r.Gate.MaxMode()) {
			return nil, nil, fmt.Errorf("requested mode %q exceeds the configured ceiling %q", mode, r.Gate.MaxMode())
		}
	}
	r.mu.Lock()
	previous := r.changing
	if lazy && r.active.mode != ConnNone {
		c := r.active
		r.mu.Unlock()
		return nil, c, nil
	}
	if lazy && previous != nil {
		r.mu.Unlock()
		select {
		case <-previous.done:
			return nil, previous.connection, previous.err
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	if previous != nil {
		previous.cancel(errSuperseded)
	}
	changeCtx, cancel := context.WithCancelCause(ctx)
	op := &connectionChange{cancel: cancel, done: make(chan struct{}), mode: mode, modeEpoch: r.modeEpoch, reason: reason}
	r.changing = op
	r.mu.Unlock()

	var result any
	var err error
	select {
	case r.lifecycleSlot <- struct{}{}:
		defer func() { <-r.lifecycleSlot }()
		if changeCtx.Err() == nil {
			result, err = action(changeCtx, args)
		}
	case <-changeCtx.Done():
	}
	r.mu.Lock()
	if cause := context.Cause(changeCtx); cause != nil {
		err = errors.Join(cause, err)
	}
	op.connection, op.err = r.active, err
	if r.changing == op {
		r.changing = nil
	}
	close(op.done)
	r.mu.Unlock()
	cancel(nil)
	return result, op.connection, err
}

func (r *Runtime) explicit(ctx context.Context, reason string, args map[string]any, action changeAction) (any, error) {
	out, _, err := r.change(ctx, false, reason, args, action)
	return out, err
}

func (r *Runtime) Connect(ctx context.Context, args map[string]any) (any, error) {
	return r.explicit(ctx, "connect_astrbot", args, r.connect)
}

func (r *Runtime) ConnectHosted(ctx context.Context, args map[string]any) (any, error) {
	return r.explicit(ctx, "connect_astrbot", args, r.connectHosted)
}

func (r *Runtime) ConnectAttach(ctx context.Context, args map[string]any) (any, error) {
	return r.explicit(ctx, "connect_astrbot", args, r.connectAttach)
}

func (r *Runtime) StartManaged(ctx context.Context, args map[string]any) (any, error) {
	return r.explicit(ctx, "start_astrbot", args, r.startManaged)
}

func (r *Runtime) Stop(ctx context.Context, args map[string]any) (any, error) {
	return r.explicit(ctx, "", args, r.stop)
}

func (r *Runtime) Restart(ctx context.Context, args map[string]any) (any, error) {
	if err := r.Gate.Require(capability.ModeDev, "restart_astrbot"); err != nil {
		return nil, err
	}
	return r.explicit(ctx, "", args, r.restart)
}

func (r *Runtime) setMode(mode capability.Mode, reason string) (capability.ChangeResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.Gate.SetMode(mode, reason)
	if err == nil {
		r.modeEpoch++
	}
	return result, err
}
