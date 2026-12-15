// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"net/netip"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestStepProperties feeds Step arbitrary input sequences, including forged
// worker reports, and checks every step with checkStep. Unlike the simulated
// world, nothing here is honest, so this covers the structural invariants
// even when the engine or worker misbehaves. Values are drawn near the ones
// that matter (P, Z, the current timer generations) so that deep states are
// reached.
func TestStepProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		z := rapid.Uint64Range(0, 300).Draw(t, "Z")
		d := rapid.Uint64Range(0, z).Draw(t, "D")
		l := rapid.Uint64Range(d, z).Draw(t, "L")
		p := DefaultParams()
		p.Overlap = rapid.SampledFrom([]uint64{0, 1, 16, 64}).Draw(t, "O")
		p.CheckpointBytes = rapid.Uint64Range(0, 64).Draw(t, "checkpoint bytes")
		p.DigestRequired = rapid.Bool().Draw(t, "digest required")
		offer := OfferInfo{Name: "f", Addr: netip.MustParseAddr("192.0.2.1"), Port: 9, Size: z,
			Passive: rapid.Bool().Draw(t, "passive")}

		s := NewState(rapid.Uint32Range(0, 3).Draw(t, "attempt"))
		gens := [timerCount]uint32{}
		now := time.Duration(0)
		commits := 0
		for i := range rapid.IntRange(1, 300).Draw(t, "steps") {
			in := drawInput(t, s, offer, z, l, d, gens)
			next, acts := Step(s, in, now, &p)
			checkStep(t, s, next, in, acts, unknownLen, p.DigestRequired)
			for _, a := range acts {
				switch a.Kind {
				case ActSetTimer:
					gens[a.Timer] = a.Gen
				case ActCommit:
					commits++
				}
			}
			if commits > 1 {
				t.Fatalf("INV-6: %d commits by step %d", commits, i)
			}
			s = next
			now += time.Duration(rapid.Int64Range(0, int64(time.Minute)).Draw(t, "dt"))
		}
	})
}

func drawInput(t *rapid.T, s State, offer OfferInfo, z, l, d uint64, gens [timerCount]uint32) Input {
	near := func(label string, vals ...uint64) uint64 {
		if rapid.IntRange(0, 4).Draw(t, label+" any") == 0 {
			return rapid.Uint64Range(0, z+2).Draw(t, label)
		}
		return rapid.SampledFrom(vals).Draw(t, label)
	}
	a := s.acct
	kind := InputKind(rapid.IntRange(0, int(inputCount)-1).Draw(t, "input"))
	if rapid.IntRange(0, 2).Draw(t, "guided") != 0 {
		kind = guided(t, s)
	}
	in := Input{Kind: kind}
	switch kind {
	case InPreflight:
		in.OK = rapid.IntRange(0, 5).Draw(t, "ok") != 0
		in.L, in.D = near("L", l), near("D", d)
		in.SidecarSize, in.HasSidecarSize = near("sidecar", z), rapid.Bool().Draw(t, "has sidecar")
	case InNotice:
		in.Hint = NoticeHint(rapid.IntRange(0, int(hintCount)).Draw(t, "hint"))
	case InOffer:
		in.Offer, in.FromBot = offer, rapid.IntRange(0, 5).Draw(t, "from bot") != 0
		if rapid.IntRange(0, 5).Draw(t, "changed") == 0 {
			in.Offer.Size = near("size", z+1, z)
		}
	case InVerdict:
		in.OK = rapid.IntRange(0, 5).Draw(t, "ok") != 0
		in.Err = ErrorKind(rapid.IntRange(0, int(kindCount)).Draw(t, "err"))
	case InAccept:
		in.Port, in.Position = offer.Port, near("position", a.P, a.P+1)
		if rapid.IntRange(0, 5).Draw(t, "bad port") == 0 {
			in.Port++
		}
	case InBytes:
		in.N = near("n", 1, a.Vt, z-min(z, a.P+a.R+s.inflight), 7)
	case InChunkDone:
		in.N = near("n", s.inflight, 1, 7)
		in.Chunk = ChunkOutcome(rapid.SampledFrom([]int{0, 0, 0, 0, 1, 2, 3, 4, 5}).Draw(t, "chunk"))
	case InTimer:
		in.Timer = TimerKind(rapid.IntRange(0, int(timerCount)).Draw(t, "timer"))
		if in.Timer < timerCount {
			in.Gen = gens[in.Timer] + uint32(rapid.SampledFrom([]int{0, 0, 0, 1, -1}).Draw(t, "gen"))
		}
	case InCheckpointDone:
		in.Checkpoint = CheckpointOutcome(rapid.IntRange(0, int(checkpointCount)).Draw(t, "checkpoint"))
		in.Position = near("T", a.A(), a.D, a.A()+1)
	case InVerifyDone:
		in.OK = rapid.IntRange(0, 5).Draw(t, "ok") != 0
		in.Length = near("length", z, z-min(z, 1))
		in.Digest = DigestOutcome(rapid.IntRange(0, int(digestCount)).Draw(t, "digest"))
		in.Integrity = IntegrityLevel(rapid.IntRange(0, int(integrityCount)).Draw(t, "integrity"))
	case InFinalizeDone:
		in.Finalize = FinalizeOutcome(rapid.IntRange(0, int(finalizeCount)).Draw(t, "finalize"))
		in.Publication = Publication(rapid.IntRange(0, int(publicationCount)).Draw(t, "publication"))
		in.IntentPersisted = rapid.Bool().Draw(t, "intent")
	case InReconciled:
		in.Probe = ProbeResult(rapid.IntRange(0, int(probeCount)).Draw(t, "probe"))
	}
	return in
}

// guided picks the input that moves s along the success path, so sequences
// reach the late states often.
func guided(t *rapid.T, s State) InputKind {
	switch s.kind {
	case StatePreflight:
		return InPreflight
	case StateRequesting:
		return InRequestSent
	case StateAwaitingOffer, StateQueued:
		return InOffer
	case StateOfferReceived:
		return InVerdict
	case StateResumeRequested:
		return InAccept
	case StateConnecting, StateListening:
		return InSocketReady
	case StateVerifyingOverlap, StateReceiving:
		if s.inflight > 0 && rapid.Bool().Draw(t, "process") {
			return InChunkDone
		}
		return rapid.SampledFrom([]InputKind{InBytes, InBytes, InBytes, InCheckpointDone, InTimer}).Draw(t, "data input")
	case StateDraining:
		return InPeerClosed
	case StateVerifying:
		if s.awaitingClaim {
			return InGateClaimed
		}
		return InVerifyDone
	case StateFinalizing:
		if s.pubUnknown {
			return InReconciled
		}
		return InFinalizeDone
	}
	return InCancel
}
