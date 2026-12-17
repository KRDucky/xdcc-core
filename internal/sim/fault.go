// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import "time"

// Profile is the sender software a bot imitates.
type Profile uint8

const (
	// Spec1994 is the original DCC as specified [S3, S4]: an unquoted offer
	// with a size, stop-and-wait in 1 KiB packets, 4-byte cumulative ACKs,
	// close after the final ACK. No notices, queue, RESUME or passive mode.
	Spec1994 Profile = iota
	// IrofferLike is iroffer-dinoex as read at the pinned commit [I1]:
	// notices (§6), slots and a queue, quoted or underscored names (§7.3),
	// RESUME and ACCEPT with t_find_resume matching (§9), passive offers with
	// the transfer id as token (§8), run-ahead sending with ACK-width
	// detection (§10, §11.3), and the §12 timeouts.
	IrofferLike
)

func (p Profile) String() string {
	switch p {
	case Spec1994:
		return "spec-1994"
	case IrofferLike:
		return "iroffer-like"
	}
	return "unknown profile"
}

// FaultKind is one injected deviation or failure (§3.3).
type FaultKind uint8

const (
	FaultResetAt             FaultKind = iota // send RST once Offset bytes are written
	FaultCloseAt                              // close (FIN) early, once Offset bytes are written
	FaultStallAt                              // stop sending at Offset, keep the connection open
	FaultExtraBytes                           // send N bytes beyond the offered size
	FaultCorruptAt                            // flip the byte at Offset: same-length corruption
	FaultRefuse                               // active offer whose port refuses connections
	FaultBlackHole                            // accept the connection, never send
	FaultSlow                                 // write N bytes at a time, Delay apart
	FaultCloseBeforeFinalAck                  // close right after the last byte
	FaultRSTAfterLastByte                     // RST right after the last byte
	FaultDuplicateOffer                       // send the offer twice
	FaultChangedReOffer                       // re-send the offer with size + 1
	FaultNoNotice                             // send no "Sending you pack" notice
	FaultNoticeAfterOffer                     // send the notice after the offer
	FaultMisleadingCompleted                  // "Transfer Completed" notice once Offset bytes are written
	FaultWrongMD5                             // completion notice with a wrong md5sum
	FaultIgnoreResume                         // never answer DCC RESUME
	FaultAcceptWrongPosition                  // ACCEPT a position other than the one asked
	FaultAcceptWrongPort                      // ACCEPT with the wrong port
	FaultAcceptWrongToken                     // passive ACCEPT with the wrong token
	FaultAcceptName                           // ACCEPT naming Text, such as file.ext
	FaultUnsolicitedAccept                    // send an ACCEPT nobody asked for, before the offer
	FaultContentChanged                       // serve Content instead of the pack's own bytes
	FaultOfferText                            // send Text as the CTCP body of the offer, verbatim
	FaultNoFinalCTCP                          // omit the offer's final 0x01
	FaultLowercaseTag                         // "dcc send" in lower case
	FaultQuit                                 // the bot quits IRC right after the offer
	FaultThirdPartyOffer                      // a second nick, Text, sends the same offer
	FaultNoSize                               // active offer in the legacy shape, without a size
	FaultNoAckRead                            // never read ACKs while sending (iroffer-like only)
	FaultHalfOpen                             // at Offset go silent: no data, no FIN, no RST, until stopped
	FaultUnreachable                          // as FaultRefuse, but the transfer waits for a connection until cancelled
	FaultLateAccept                           // apply RESUME at once, send its ACCEPT Delay later
	FaultResumeNotice                         // answer RESUME with notice Text, Delay later, before any ACCEPT
	faultCount
)

// Fault is one fault with its parameters. Attempt selects the transfer it
// applies to, counted from 1 per requesting nick and pack; 0 means every one.
type Fault struct {
	Kind    FaultKind
	Offset  uint64
	N       uint64
	Delay   time.Duration
	Text    string
	Content Content
	Attempt int
}

var faultInfo = [faultCount]struct{ name, source string }{
	{"reset at offset", "§3.3 Connection: reset at seeded offsets; [X2] reset near the end"},
	{"FIN early", "§3.3 Connection: FIN early"},
	{"stall", "§3.3 Connection: stall; [I1 §12] 180 s without contact"},
	{"more than offered", "§3.3 Data; PROTOCOL_SPEC §10 rule 6"},
	{"same-length corruption", "§3.3 Data; PROTOCOL_SPEC §6 rule 4"},
	{"connection refused", "§3.3 Connection: refused"},
	{"black hole", "§3.3 Connection: black hole"},
	{"slowloris", "§3.3 Connection: slowloris"},
	{"close before final ACK", "§3.3 ACK; PROTOCOL_SPEC §11.3 premature close"},
	{"RST after last byte", "§3.3 Connection; PROTOCOL_SPEC §11.3 hypothesis [?]"},
	{"duplicate offer", "PROTOCOL_SPEC §12: iroffer reminders may resend DCC SEND [I1]"},
	{"changed re-offer", "§3.3 Offers: changed re-offer; ARCHITECTURE §7.2 OfferChanged"},
	{"missing notice", "§3.3 Standard scenarios: missing notice; PROTOCOL_SPEC §6"},
	{"notice after offer", "§3.3 Standard scenarios: notice after offer"},
	{"misleading Transfer Completed", "§3.3 Notices; PROTOCOL_SPEC §6 rule 2"},
	{"wrong MD5", "§3.3 Notices; PROTOCOL_SPEC §6 rule 4"},
	{"no ACCEPT", "§3.3 Resume: none; PROTOCOL_SPEC §9"},
	{"wrong ACCEPT position", "§3.3 Resume; PROTOCOL_SPEC §9 rule 3"},
	{"wrong ACCEPT port", "§3.3 Resume; PROTOCOL_SPEC §9 rule 2"},
	{"wrong ACCEPT token", "§3.3 Resume; PROTOCOL_SPEC §8"},
	{"rewritten ACCEPT name", "PROTOCOL_SPEC §9: file.ext [V1], rewritten names [I1]"},
	{"unsolicited ACCEPT", "PROTOCOL_SPEC §9 rule 4"},
	{"pack changed", "PROTOCOL_SPEC §12: Pack file changed [I1]; §3.3 Data"},
	{"raw offer text", "§3.3 Offers and Hostile: malformed offers, PROTOCOL_SPEC §7.4"},
	{"missing final 0x01", "§3.3 CTCP; PROTOCOL_SPEC §4 [S5]"},
	{"lowercase tag", "§3.3 CTCP; PROTOCOL_SPEC §4 rule 4 [I1, I3]"},
	{"bot quits", "§3.3 IRC: bot quits"},
	{"third-party offer", "§3.3 Offers: third-party nick; SECURITY.md request correlation"},
	{"offer without size", "PROTOCOL_SPEC §7.1: size optional, old clients omit it [S3]; §7.4 Legacy shape"},
	{"ACKs never read", "§3.3 ACK: no read; PROTOCOL_SPEC §10: mIRC sends \"even if it receives no acks at all\" [V2]"},
	{"half-open", "§3.3 Connection: half-open; the peer vanished without FIN or RST"},
	{"unreachable port", "M11: a bot whose advertised port cannot be reached keeps the transfer waiting [M11_REPORT]"},
	{"late ACCEPT", "M11: iroffer 3.34 logged Resumed at once, its paced ACCEPT came 57 s later [M11_REPORT]"},
	{"notice answering RESUME", "PROTOCOL_SPEC §9 Sender rejection: iroffer answers a RESUME it refuses with a notice and no ACCEPT [I1]; ARCHITECTURE §7.2 ResumeRequested notices (F15)"},
}

func (k FaultKind) String() string {
	if k < faultCount {
		return faultInfo[k].name
	}
	return "unknown fault"
}

// Source cites where the behaviour comes from.
func (k FaultKind) Source() string {
	if k < faultCount {
		return faultInfo[k].source
	}
	return ""
}
