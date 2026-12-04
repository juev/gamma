package session

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

const writerProcess = "GAMMA_TEST_SESSION_WRITER"

func TestBranchWriterGateAcrossProcesses(t *testing.T) {
	store, meta := newSession(t)
	branchID := meta.InitialBranchID
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHoldBranchWriterInChild$", "--", meta.ID, branchID)
	cmd.Env = append(os.Environ(), writerProcess+"=1")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("child did not lock branch: %q, %v", line, err)
	}

	if writer, err := store.OpenWriter(meta.ID, branchID); !errors.Is(err, ErrBranchBusy) {
		if writer != nil {
			_ = writer.Close()
		}
		t.Fatalf("second writer on the same branch got %v, want ErrBranchBusy", err)
	}
	assertEntries(t, store, meta.ID, branchID, "from child")

	otherBranch, err := store.Fork(meta.ID, branchID, 1)
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := store.OpenWriter(meta.ID, otherBranch)
	if err != nil {
		t.Fatal(err)
	}
	defer sibling.Close()
	appendEvent(t, sibling, 2, "from parent")

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("expected writer process to be killed")
	}
	writer, err := store.OpenWriter(meta.ID, branchID)
	if err != nil {
		t.Fatalf("lock survived writer exit: %v", err)
	}
	defer writer.Close()
	appendEvent(t, writer, 2, "after crash")
	assertEntries(t, store, meta.ID, branchID, "from child", "after crash")
	history, err := store.History(meta.ID, otherBranch)
	if err != nil || len(history) != 2 || string(history[0].Data) != `"from child"` ||
		string(history[1].Data) != `"from parent"` {
		t.Fatalf("unexpected sibling history: %v, %v", history, err)
	}
}

func TestHoldBranchWriterInChild(t *testing.T) {
	if os.Getenv(writerProcess) != "1" {
		return
	}
	if len(os.Args) != 5 {
		t.Fatalf("expected session and branch ID arguments, got %d arguments", len(os.Args))
	}
	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	writer, err := store.OpenWriter(os.Args[3], os.Args[4])
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	appendEvent(t, writer, 1, "from child")
	fmt.Fprintln(os.Stdout, "ready")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
