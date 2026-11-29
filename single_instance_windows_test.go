//go:build windows

package main

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestSingleInstanceBlocksDuplicateAndActivatesPrimary(t *testing.T) {
	scope := t.TempDir()

	primary, isPrimary, err := acquireSingleInstance(scope, true, false)
	if err != nil || !isPrimary || primary == nil {
		t.Fatalf("expected primary lock to succeed: isPrimary=%v err=%v", isPrimary, err)
	}
	defer primary.Close()

	activated := make(chan struct{}, 4)
	primary.SetHandler(func() {
		activated <- struct{}{}
	})

	// Second GUI launch must NOT become primary and MUST notify the primary to activate.
	dup, isDupPrimary, err := acquireSingleInstance(scope, true, false)
	if err != nil {
		t.Fatalf("duplicate launch returned unexpected error: %v", err)
	}
	if isDupPrimary || dup != nil {
		if dup != nil {
			dup.Close()
		}
		t.Fatalf("expected duplicate launch to be blocked (isPrimary=%v)", isDupPrimary)
	}
	select {
	case <-activated:
	case <-time.After(2 * time.Second):
		t.Fatal("expected primary activation callback on duplicate launch")
	}

	// Hidden --autostart duplicate launch (activate=false) must be blocked without raising window.
	dupSilent, isDupSilentPrimary, err := acquireSingleInstance(scope, false, false)
	if err != nil || isDupSilentPrimary || dupSilent != nil {
		if dupSilent != nil {
			dupSilent.Close()
		}
		t.Fatalf("expected silent duplicate launch to be blocked: isPrimary=%v err=%v", isDupSilentPrimary, err)
	}
	select {
	case <-activated:
		t.Fatal("did not expect activation when activate=false")
	case <-time.After(200 * time.Millisecond):
	}

	// Closing primary frees the mutex/pipe for a fresh instance.
	primary.Close()

	next, isNextPrimary, err := acquireSingleInstance(scope, true, false)
	if err != nil || !isNextPrimary || next == nil {
		t.Fatalf("expected re-acquire after Close to succeed: isPrimary=%v err=%v", isNextPrimary, err)
	}
	next.Close()
}

func TestSingleInstanceBuffersEarlyActivationBeforeStartup(t *testing.T) {
	scope := t.TempDir()

	primary, isPrimary, err := acquireSingleInstance(scope, true, false)
	if err != nil || !isPrimary || primary == nil {
		t.Fatalf("expected primary lock to succeed: isPrimary=%v err=%v", isPrimary, err)
	}
	defer primary.Close()

	// Duplicate arrives before App.startup calls SetHandler.
	dup, isDupPrimary, err := acquireSingleInstance(scope, true, false)
	if err != nil || isDupPrimary || dup != nil {
		t.Fatalf("expected early duplicate launch to be blocked: isPrimary=%v err=%v", isDupPrimary, err)
	}

	fired := make(chan struct{}, 2)
	primary.SetHandler(func() {
		fired <- struct{}{}
	})
	select {
	case <-fired:
	case <-time.After(time.Second):
		t.Fatal("expected buffered early activation to run immediately when SetHandler is installed")
	}
}

func TestSingleInstanceWaitsAndAcquiresWhenPreviousExits(t *testing.T) {
	scope := t.TempDir()

	primary, isPrimary, err := acquireSingleInstance(scope, true, false)
	if err != nil || !isPrimary || primary == nil {
		t.Fatalf("expected primary lock to succeed: isPrimary=%v err=%v", isPrimary, err)
	}

	var closed atomic.Bool
	go func() {
		time.Sleep(220 * time.Millisecond)
		closed.Store(true)
		primary.Close()
	}()

	relaunch, isRelaunchPrimary, err := acquireSingleInstance(scope, true, true)
	if err != nil || !isRelaunchPrimary || relaunch == nil {
		t.Fatalf("expected waitIfExiting acquire to take over once primary exits: isPrimary=%v err=%v", isRelaunchPrimary, err)
	}
	defer relaunch.Close()

	if !closed.Load() {
		t.Fatal("relaunch should only acquire after previous primary closed")
	}
}
