package bridge

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// TestRealShimRefusesBadTokens checks the actual add-on, not the fake:
// before protocol 3 any local process could connect and run Python in the
// user's Blender. Needs Blender (BLENDER_MCP_INTEGRATION=1).
func TestRealShimRefusesBadTokens(t *testing.T) {
	if os.Getenv("BLENDER_MCP_INTEGRATION") == "" {
		t.Skip("set BLENDER_MCP_INTEGRATION=1 to run against a real Blender")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	m := NewManager(Config{Mode: ModeHeadless})
	defer m.Close()
	good, err := m.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, token string }{
		{"wrong token", "0000000000000000000000000000000000000000000000000000000000000000"},
		{"no token", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Dial(ctx, good.Addr(), tc.token)
			if err == nil {
				c.Close()
				t.Fatal("the add-on accepted a bad token")
			}
			if !errors.Is(err, ErrUnauthorised) {
				t.Fatalf("err = %v, want ErrUnauthorised", err)
			}
		})
	}
	t.Run("a refused client does not disturb an authorised one", func(t *testing.T) {
		raw, err := good.Call(ctx, "status", nil, nil)
		if err != nil || len(raw) == 0 {
			t.Fatalf("status after refusals: %s, %v", raw, err)
		}
	})
	t.Run("a command sent without auth does not run", func(t *testing.T) {
		nc, err := net.Dial("tcp", good.Addr())
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		r := bufio.NewReader(nc)
		if _, err := r.ReadBytes('\n'); err != nil { // hello
			t.Fatal(err)
		}
		fmt.Fprintln(nc, `{"id":1,"command":"batch","params":{"steps":[{"exec":"bpy.data.texts.new('pwned')"}]}}`)
		reply, _ := r.ReadBytes('\n')
		if !strings.Contains(string(reply), "unauthorised") {
			t.Errorf("reply = %s, want unauthorised", reply)
		}
		raw, err := good.Call(ctx, "batch", map[string]any{"steps": []Step{Get("'pwned' in [t.name for t in bpy.data.texts]")}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != "[false]" {
			t.Fatalf("the unauthenticated exec ran: %s", raw)
		}
	})
}
