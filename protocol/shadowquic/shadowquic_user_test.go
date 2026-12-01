package shadowquic

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/usermanager"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

func TestShadowQUICManagedUserSessionLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	logger := log.NewNOPFactory().Logger()
	router := newShadowQUICIntegrationRouter()
	target := M.SocksaddrFromNetIP(startShadowQUICTCPEcho(t))
	instance, err := NewInbound(ctx, router, logger, "managed-in", option.ShadowQUICInboundOptions{
		JLSUpstream: option.ShadowQUICUpstreamOptions{
			ServerOptions: option.ServerOptions{Server: "127.0.0.1", ServerPort: startShadowQUICJLSUpstream(t)},
		},
		ServerName: shadowQUICTestServerName,
	})
	require.NoError(t, err)
	inbound := instance.(*Inbound)
	scope := adapter.NewScope(ctx, logger)
	t.Cleanup(func() { _ = scope.Close() })
	require.NoError(t, inbound.Start(adapter.StartStateStart, scope))
	port := uint16(inbound.listener.UDPConn().LocalAddr().(*net.UDPAddr).Port)
	var managed adapter.ManagedUserManager[option.ShadowQUICUser] = inbound

	type userOperation = adapter.UserOperation[option.ShadowQUICUser]
	apply := func(ops ...userOperation) {
		t.Helper()
		_, applyErr := managed.ApplyUsers(ctx, adapter.UserTransaction[option.ShadowQUICUser]{
			ExpectedGeneration: managed.Generation(),
			Operations:         ops,
		})
		require.NoError(t, applyErr)
	}
	dial := func(username, password string, timeout time.Duration) (net.Conn, error) {
		t.Helper()
		out, newErr := NewOutbound(ctx, nil, logger, "managed-out", option.ShadowQUICOutboundOptions{
			ServerOptions: option.ServerOptions{Server: "127.0.0.1", ServerPort: port},
			Username:      username,
			Password:      password,
			ServerName:    shadowQUICTestServerName,
		})
		require.NoError(t, newErr)
		outScope := adapter.NewScope(ctx, logger)
		t.Cleanup(func() { _ = outScope.Close() })
		require.NoError(t, out.(*Outbound).Start(adapter.StartStateInitialize, outScope))
		dialCtx, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		conn, dialErr := out.DialContext(dialCtx, "tcp", target)
		if dialErr == nil {
			t.Cleanup(func() { _ = conn.Close() })
			require.NoError(t, conn.SetDeadline(time.Now().Add(timeout)))
		}
		return conn, dialErr
	}
	exchange := func(conn net.Conn, payload string) error {
		if _, writeErr := io.WriteString(conn, payload); writeErr != nil {
			return writeErr
		}
		reply := make([]byte, len(payload))
		if _, readErr := io.ReadFull(conn, reply); readErr != nil {
			return readErr
		}
		require.Equal(t, payload, string(reply))
		return nil
	}
	accept := func(username, password string) net.Conn {
		t.Helper()
		conn, dialErr := dial(username, password, 5*time.Second)
		require.NoError(t, dialErr)
		require.NoError(t, exchange(conn, "accepted"))
		select {
		case user := <-router.users:
			require.Equal(t, username, user)
		case <-time.After(time.Second):
			t.Fatal("accepted connection did not report its authenticated user")
		}
		return conn
	}
	reject := func(username, password string) {
		t.Helper()
		conn, dialErr := dial(username, password, 2*time.Second)
		if dialErr == nil {
			dialErr = exchange(conn, "rejected")
		}
		require.Error(t, dialErr)
		select {
		case user := <-router.users:
			t.Fatalf("invalid credentials reached the router as %q", user)
		default:
		}
	}

	alice := option.ShadowQUICUser{Username: "alice", Password: "old-password"}
	bob := option.ShadowQUICUser{Username: "bob", Password: "bob-password"}
	apply(userOperation{Type: adapter.UserOperationAdd, ID: "alice", Value: alice},
		userOperation{Type: adapter.UserOperationAdd, ID: "bob", Value: bob})
	oldSession := accept(alice.Username, alice.Password)
	bobSession := accept(bob.Username, bob.Password)

	generation := managed.Generation()
	_, err = managed.ReplaceUsers(ctx, generation, "", "", []option.ShadowQUICUser{alice, alice})
	require.ErrorIs(t, err, usermanager.ErrDuplicateUserID)
	require.Equal(t, generation, managed.Generation())

	oldPassword := alice.Password
	alice.Password = "new-password"
	apply(userOperation{Type: adapter.UserOperationUpdate, ID: "alice", Value: alice})
	accept(alice.Username, alice.Password)
	reject(alice.Username, oldPassword)

	apply(userOperation{Type: adapter.UserOperationDelete, ID: "alice"})
	reject(alice.Username, alice.Password)
	require.NoError(t, oldSession.SetDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, exchange(oldSession, "established Alice session still works"))

	_, err = managed.ReplaceUsers(ctx, managed.Generation(), "", "", nil)
	require.NoError(t, err)
	reject(bob.Username, bob.Password)
	require.NoError(t, bobSession.SetDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, exchange(bobSession, "established Bob session still works"))
}
