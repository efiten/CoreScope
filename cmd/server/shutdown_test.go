package main

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestServeUntilShutdown(t *testing.T) {
	closed := func() error { return http.ErrServerClosed }

	// The cleanup is still running when the listener returns.
	done, returned := make(chan struct{}), make(chan error, 1)
	go func() { returned <- serveUntilShutdown(closed, done, time.Hour) }()
	select {
	case <-returned:
		t.Fatal("returned before the cleanup was done")
	case <-time.After(50 * time.Millisecond):
	}
	close(done)
	if err := <-returned; err != nil {
		t.Fatal(err)
	}

	// Cleanup that hangs does not keep the process.
	if err := serveUntilShutdown(closed, make(chan struct{}), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// A listen error returns at once.
	listen := errors.New("address in use")
	if err := serveUntilShutdown(func() error { return listen }, make(chan struct{}), time.Hour); err != listen {
		t.Fatalf("err = %v", err)
	}
}
