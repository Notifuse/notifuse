package smtp_bridge

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"

	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// protocolClient drives the bridge over a raw TCP connection, so that a test can
// send command sequences a well-behaved SMTP client library would never produce.
type protocolClient struct {
	t    *testing.T
	conn net.Conn
	text *textproto.Conn
}

// startPlaintextBridge starts the bridge in ModeOff on a free local port, with an
// authenticator that accepts any credentials, and returns the running server.
// The server is shut down when the test ends, after its sessions have drained.
func startPlaintextBridge(t *testing.T) (*Server, string) {
	t.Helper()

	ctrl := gomock.NewController(t)

	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	authenticator := func(username, password string) (string, error) {
		return "user-1", nil
	}
	handler := func(userID, from string, to []string, data []byte) error {
		return nil
	}
	backend := NewBackend(authenticator, handler, mockLogger)

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := probe.Addr().(*net.TCPAddr).Port
	require.NoError(t, probe.Close())

	server, err := NewServer(ServerConfig{
		Host:   "127.0.0.1",
		Port:   port,
		Domain: "localhost",
		Mode:   ModeOff,
		Logger: mockLogger,
	}, backend)
	require.NoError(t, err)

	errChan := make(chan error, 1)
	go func() { errChan <- server.Start() }()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		select {
		case <-errChan:
		case <-time.After(5 * time.Second):
		}
	})

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(2 * time.Second)
	for {
		conn, dialErr := net.Dial("tcp", addr)
		if dialErr == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			require.NoError(t, dialErr, "bridge did not start listening")
		}
		time.Sleep(20 * time.Millisecond)
	}

	return server, addr
}

func dialBridge(t *testing.T, addr string) *protocolClient {
	t.Helper()

	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	c := &protocolClient{t: t, conn: conn, text: textproto.NewConn(conn)}
	code, msg := c.read()
	require.Equal(t, 220, code, "banner: %s", msg)
	return c
}

// send writes raw bytes, without adding a line ending.
func (c *protocolClient) send(raw string) {
	c.t.Helper()
	require.NoError(c.t, c.conn.SetWriteDeadline(time.Now().Add(5*time.Second)))
	w := bufio.NewWriter(c.conn)
	_, err := w.WriteString(raw)
	require.NoError(c.t, err)
	require.NoError(c.t, w.Flush())
}

// read returns the code and text of the next (possibly multi-line) reply.
func (c *protocolClient) read() (int, string) {
	c.t.Helper()
	require.NoError(c.t, c.conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	code, msg, err := c.text.ReadResponse(0)
	if code == 0 {
		require.NoError(c.t, err)
	}
	return code, msg
}

// cmd sends one command line and returns the reply.
func (c *protocolClient) cmd(line string) (int, string) {
	c.t.Helper()
	c.send(line + "\r\n")
	return c.read()
}

func (c *protocolClient) authenticate() {
	c.t.Helper()
	token := base64.StdEncoding.EncodeToString([]byte("\x00user@example.com\x00api-key"))
	code, msg := c.cmd("AUTH PLAIN " + token)
	require.Equal(c.t, 235, code, "AUTH PLAIN: %s", msg)
}

func TestServerBDATKeepsLineLengthLimitAfterChunk(t *testing.T) {
	server, addr := startPlaintextBridge(t)
	c := dialBridge(t, addr)

	code, msg := c.cmd("EHLO client.local")
	require.Equal(t, 250, code, "EHLO: %s", msg)
	require.Contains(t, msg, "CHUNKING")
	c.authenticate()

	code, msg = c.cmd("MAIL FROM:<sender@example.com>")
	require.Equal(t, 250, code, "MAIL: %s", msg)
	code, msg = c.cmd("RCPT TO:<rcpt@example.com>")
	require.Equal(t, 250, code, "RCPT: %s", msg)

	// A chunk that is not the last one: the transaction stays open.
	c.send("BDAT 4\r\nabcd")
	code, msg = c.read()
	require.Equal(t, 250, code, "BDAT: %s", msg)

	// A command line longer than the server's line limit, sent between two chunks.
	maxLine := server.server.MaxLineLength
	require.Positive(t, maxLine)
	code, msg = c.cmd("NOOP " + strings.Repeat("x", maxLine+1))

	assert.Equal(t, 500, code, "an over-long line after a BDAT chunk must be refused, got %d %s", code, msg)
}

func TestServerKeepsAuthenticationAfterSecondEHLO(t *testing.T) {
	_, addr := startPlaintextBridge(t)
	c := dialBridge(t, addr)

	code, msg := c.cmd("EHLO client.local")
	require.Equal(t, 250, code, "EHLO: %s", msg)
	c.authenticate()

	// Some clients greet again after authenticating.
	code, msg = c.cmd("EHLO client.local")
	require.Equal(t, 250, code, "second EHLO: %s", msg)

	code, msg = c.cmd("MAIL FROM:<sender@example.com>")
	assert.Equal(t, 250, code, "MAIL after a second EHLO must be accepted, got %d %s", code, msg)

	code, msg = c.cmd("RCPT TO:<rcpt@example.com>")
	assert.Equal(t, 250, code, "RCPT after a second EHLO must be accepted, got %d %s", code, msg)
}

// A message whose processing began before the shutdown is finished and answered. The session cannot
// begin another one, and the shutdown ends with it.
func TestServerShutdownFinishesTheMessageInProgress(t *testing.T) {
	server, addr := startPlaintextBridge(t)
	processing, finish := make(chan struct{}), make(chan struct{})
	server.backend.handler = func(string, string, []string, []byte) error {
		close(processing)
		<-finish
		return nil
	}
	c := dialBridge(t, addr)
	code, msg := c.cmd("EHLO client.local")
	require.Equal(t, 250, code, msg)
	c.authenticate()
	for _, line := range []string{"MAIL FROM:<sender@example.com>", "RCPT TO:<rcpt@example.com>"} {
		code, msg = c.cmd(line)
		require.Equal(t, 250, code, msg)
	}
	code, msg = c.cmd("DATA")
	require.Equal(t, 354, code, msg)
	c.send("Subject: hello\r\n\r\nhello\r\n.\r\n")
	<-processing

	stopped := make(chan error, 1)
	go func() { stopped <- server.Shutdown(context.Background()) }()
	require.Eventually(t, server.backend.stopping.Load, 5*time.Second, time.Millisecond)
	select {
	case <-stopped:
		t.Fatal("the shutdown did not wait for the message")
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)
	code, msg = c.read()
	assert.Equal(t, 250, code, msg)
	code, msg = c.cmd("MAIL FROM:<sender@example.com>")
	assert.Equal(t, 451, code, msg)
	c.send("QUIT\r\n")
	select {
	case err := <-stopped:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the shutdown went on after the last session")
	}
}
