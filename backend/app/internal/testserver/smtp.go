// Package testserver provides local servers and helpers for backend tests.
package testserver

import (
	"net"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// SMTP accepts mail on a loopback port without AUTH or TLS.
type SMTP struct {
	Port int

	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	messages []Message
}

// Message keeps the envelope recipients separately from the headers and body in Data.
type Message struct {
	To   []string
	Data []byte
}

// StartSMTP starts an SMTP server and stops it when the test ends.
func StartSMTP(t *testing.T) *SMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &SMTP{Port: ln.Addr().(*net.TCPAddr).Port, conns: map[net.Conn]struct{}{}}
	var sessions sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns[conn] = struct{}{}
			s.mu.Unlock()
			sessions.Go(func() {
				if err := s.serve(conn); err != nil {
					t.Logf("mail server: %v", err)
				}
			})
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done // every accepted connection is now accounted for
		s.mu.Lock()
		for conn := range s.conns {
			_ = conn.Close()
		}
		s.mu.Unlock()
		sessions.Wait()
	})
	return s
}

// Messages returns the messages in the order the server accepted them.
func (s *SMTP) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages)
}

func (s *SMTP) serve(conn net.Conn) error {
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	tp := textproto.NewConn(conn)
	if err := tp.PrintfLine("220 localhost ESMTP"); err != nil {
		return err
	}
	var m Message
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return err
		}
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "MAIL":
			m = Message{}
		case "RCPT":
			_, addr, _ := strings.Cut(arg, ":")
			m.To = append(m.To, strings.Trim(addr, "<> "))
		case "DATA":
			if err := tp.PrintfLine("354 go ahead"); err != nil {
				return err
			}
			data, readErr := tp.ReadDotBytes()
			if readErr != nil {
				return readErr
			}
			m.Data = data
			s.mu.Lock()
			s.messages = append(s.messages, m)
			s.mu.Unlock()
		case "QUIT":
			return tp.PrintfLine("221 bye")
		}
		if err := tp.PrintfLine("250 ok"); err != nil {
			return err
		}
	}
}
