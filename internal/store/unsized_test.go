// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"strings"
	"testing"
)

// An offer without a size (ARCHITECTURE.md §7.4): Begin takes the limit as
// Z, the sidecar records size 0 and the unsized flag, a resume needs the
// same shape, and the partial is never published.
func TestUnsizedPartial(t *testing.T) {
	e := newEnv(t)
	data := content(9, 30_000)
	r := e.req("u.bin", 1<<20) // the limit, not a size
	r.Unsized = true
	w, acc, _ := e.begin(r)
	if acc.Z != 1<<20 {
		t.Fatalf("accounting %+v", acc)
	}
	noErr(t, feed(w, data, 0, 1000))
	// Verify makes the bytes durable first: an unsized transfer ends at
	// its partial name, with no finalize to sync it.
	if res := w.Do(Job{Kind: JobVerify}); res.Err != nil || res.Length != uint64(len(data)) {
		t.Fatalf("verify %+v", res)
	}
	if sc := string(e.read("u.bin.xdccmeta")); !strings.Contains(sc, `"durable_offset":30000`) {
		t.Fatalf("verify did not record D: %s", sc)
	}
	if res := w.Do(Job{Kind: JobFinalize}); res.Err == nil || res.Claimed {
		t.Fatalf("an unsized partial was finalized: %+v", res)
	}
	close(w.Jobs())
	<-w.Exited()

	sc := string(e.read("u.bin.xdccmeta"))
	if !strings.Contains(sc, `"size":0`) || !strings.Contains(sc, `"unsized":true`) {
		t.Fatalf("sidecar %s", sc)
	}
	if e.exists("u.bin") {
		t.Fatal("published")
	}
	p, ok := e.s.Inspect(r.Name)
	if !ok || p.Held != HeldNone || !p.Unsized || p.Size != 0 || p.Length != 30_000 || p.DurableOffset != 30_000 {
		t.Fatalf("inspect %+v", p)
	}

	// The same unsized request resumes; a sized one is another file.
	sized := e.req("u.bin", 30_000)
	e.mustHold(sized, HeldIdentityMismatch)
	w, acc, _ = e.begin(r)
	if acc.E != 30_000 || acc.P != 30_000-64 {
		t.Fatalf("resume accounting %+v", acc)
	}
	close(w.Jobs())
	<-w.Exited()
}

// A sized sidecar written before this change encodes exactly as it did: the
// flag is omitted when false, so the checksum is unchanged.
func TestSizedSidecarUnchanged(t *testing.T) {
	sc := Sidecar{Version: sidecarVersion, Phase: PhaseReceiving, Size: 7}
	if strings.Contains(string(sc.encode()), "unsized") {
		t.Fatalf("%s", sc.encode())
	}
	if _, err := decodeSidecar(sc.encode()); err != nil {
		t.Fatal(err)
	}
}

// A sync failure in an unsized verify is reported, and poisons the worker.
func TestUnsizedVerifySyncFails(t *testing.T) {
	e := newEnv(t)
	r := e.req("u.bin", 1<<20)
	r.Unsized = true
	w, _, _ := e.begin(r)
	noErr(t, feed(w, content(9, 5000), 0, 1000))
	e.arm(Failpoint{Step: StepCP2, Mode: FailBefore, Err: errors.New("EIO"), Times: 1})
	res := w.Do(Job{Kind: JobVerify})
	var se *Error
	if !errors.As(res.Err, &se) || se.Kind != KindDurability {
		t.Fatalf("verify %+v", res)
	}
	close(w.Jobs())
	<-w.Exited()
}
