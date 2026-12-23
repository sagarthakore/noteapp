package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
)

// Only one process can have the notes open. While that is the app, commands
// are handed to it over a socket next to the notes, in a directory only the
// user can open.

// ErrNotRunning means no app is there to take commands.
var ErrNotRunning = errors.New("noteapp isn't open")

// Server runs commands sent by other processes.
type Server struct {
	ln     net.Listener
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Serve starts taking commands on the socket at path. Only the process that
// has the notes open may call it: a socket already there is left over from a
// crash, and replaced.
func Serve(path string, b Backend) (*Server, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{ln: ln, cancel: cancel}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				defer conn.Close()
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				var req Request
				if json.NewDecoder(conn).Decode(&req) != nil {
					return // most likely Running
				}
				resp := Run(ctx, b, req)
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				_ = json.NewEncoder(conn).Encode(resp)
			}()
		}
	}()
	return s, nil
}

// Close stops taking commands. One being carried out is finished, but its
// changes may still have to be sent to the server.
func (s *Server) Close() {
	s.ln.Close()
	s.cancel()
	s.wg.Wait()
}

func dial(path string) (net.Conn, error) {
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return nil, ErrNotRunning
	}
	return conn, nil
}

// Running reports whether an app takes commands at path.
func Running(path string) bool {
	conn, err := dial(path)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// Send has the running app carry out a command.
func Send(path string, req Request) (resp Response, err error) {
	conn, err := dial(path)
	if err != nil {
		return resp, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(syncWait + 15*time.Second))
	if err = json.NewEncoder(conn).Encode(req); err == nil {
		err = json.NewDecoder(conn).Decode(&resp)
	}
	if err != nil {
		return resp, fmt.Errorf("the open noteapp didn't answer, so the command may or may not have been carried out: %w", err)
	}
	return resp, nil
}
