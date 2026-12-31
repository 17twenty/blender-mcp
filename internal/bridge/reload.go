package bridge

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Reload asks the GUI add-on at addr to reload itself from disk, then waits
// until an add-on speaking this binary's protocol answers there. It is how
// `blender-mcp install` takes effect without restarting Blender, which a
// protocol bump otherwise forced, losing the user's session.
//
// It returns the protocols before and after.
func Reload(ctx context.Context, addr, token string, wait time.Duration) (from, to int, err error) {
	c, err := dial(ctx, addr, token, true)
	if err != nil {
		return 0, 0, err
	}
	defer c.Close()
	from = c.Hello.Protocol
	if from < ReloadProtocol {
		return from, 0, fmt.Errorf("the running add-on speaks protocol %d, which has no reload command: restart Blender once; later upgrades can use `blender-mcp reload`", from)
	}
	if c.Hello.Background {
		return from, 0, errors.New("that is a headless Blender, which runs the add-on embedded in blender-mcp: nothing to reload")
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := c.Call(cctx, "reload", nil, nil); err != nil {
		return from, 0, fmt.Errorf("asking the add-on to reload: %w", err)
	}

	// The old add-on drops this connection when it stops. Until then, a
	// dial reaches the old add-on, so wait for the drop first; the new one
	// listens a moment after it is enabled.
	deadline := time.Now().Add(wait)
	select {
	case <-c.Done():
	case <-time.After(wait):
		return from, 0, fmt.Errorf("the add-on accepted the reload but did not stop within %s: check Blender's console, or restart Blender", wait)
	case <-ctx.Done():
		return from, 0, ctx.Err()
	}
	for {
		dctx, dcancel := context.WithTimeout(ctx, 2*time.Second)
		nc, derr := Dial(dctx, addr, token)
		dcancel()
		if derr == nil {
			to = nc.Hello.Protocol
			nc.Close()
			return from, to, nil
		}
		var pe *ProtocolError
		if errors.As(derr, &pe) {
			// The new add-on is up, but it is the same old file.
			return from, pe.AddOn, fmt.Errorf("reloaded, but the add-on on disk speaks protocol %d, not %d: run `blender-mcp install` first, then reload again", pe.AddOn, Protocol)
		}
		if time.Now().After(deadline) {
			return from, 0, fmt.Errorf("the add-on did not come back on %s within %s (%v): check Blender's console, or restart Blender", addr, wait, derr)
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return from, 0, ctx.Err()
		}
	}
}
