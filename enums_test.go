// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"strings"
	"testing"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
)

// The root enums are defined here, with their own docs, and converted at the
// boundary by value. Each constant must equal its internal counterpart, and
// print the same.
func TestEnumsMatchInternal(t *testing.T) {
	check := func(name string, root, internal uint8, rs, is string) {
		t.Helper()
		if root != internal || rs != is {
			t.Errorf("%s = %d %q, internal %d %q", name, root, rs, internal, is)
		}
	}
	check("KindInternal", uint8(KindInternal), uint8(machine.KindInternal), KindInternal.String(), machine.KindInternal.String())
	check("KindBotDenied", uint8(KindBotDenied), uint8(machine.KindBotDenied), KindBotDenied.String(), machine.KindBotDenied.String())
	check("KindInvalidPack", uint8(KindInvalidPack), uint8(machine.KindInvalidPack), KindInvalidPack.String(), machine.KindInvalidPack.String())
	check("KindOfferTimeout", uint8(KindOfferTimeout), uint8(machine.KindOfferTimeout), KindOfferTimeout.String(), machine.KindOfferTimeout.String())
	check("KindOfferChanged", uint8(KindOfferChanged), uint8(machine.KindOfferChanged), KindOfferChanged.String(), machine.KindOfferChanged.String())
	check("KindPolicyRefused", uint8(KindPolicyRefused), uint8(machine.KindPolicyRefused), KindPolicyRefused.String(), machine.KindPolicyRefused.String())
	check("KindResumeMismatch", uint8(KindResumeMismatch), uint8(machine.KindResumeMismatch), KindResumeMismatch.String(), machine.KindResumeMismatch.String())
	check("KindAcceptMismatch", uint8(KindAcceptMismatch), uint8(machine.KindAcceptMismatch), KindAcceptMismatch.String(), machine.KindAcceptMismatch.String())
	check("KindAcceptTimeout", uint8(KindAcceptTimeout), uint8(machine.KindAcceptTimeout), KindAcceptTimeout.String(), machine.KindAcceptTimeout.String())
	check("KindConnectFailed", uint8(KindConnectFailed), uint8(machine.KindConnectFailed), KindConnectFailed.String(), machine.KindConnectFailed.String())
	check("KindListenTimeout", uint8(KindListenTimeout), uint8(machine.KindListenTimeout), KindListenTimeout.String(), machine.KindListenTimeout.String())
	check("KindListenFailed", uint8(KindListenFailed), uint8(machine.KindListenFailed), KindListenFailed.String(), machine.KindListenFailed.String())
	check("KindTooSlow", uint8(KindTooSlow), uint8(machine.KindTooSlow), KindTooSlow.String(), machine.KindTooSlow.String())
	check("KindStalled", uint8(KindStalled), uint8(machine.KindStalled), KindStalled.String(), machine.KindStalled.String())
	check("KindEarlyEOF", uint8(KindEarlyEOF), uint8(machine.KindEarlyEOF), KindEarlyEOF.String(), machine.KindEarlyEOF.String())
	check("KindOverrun", uint8(KindOverrun), uint8(machine.KindOverrun), KindOverrun.String(), machine.KindOverrun.String())
	check("KindSizeMismatch", uint8(KindSizeMismatch), uint8(machine.KindSizeMismatch), KindSizeMismatch.String(), machine.KindSizeMismatch.String())
	check("KindHashMismatch", uint8(KindHashMismatch), uint8(machine.KindHashMismatch), KindHashMismatch.String(), machine.KindHashMismatch.String())
	check("KindDiskFull", uint8(KindDiskFull), uint8(machine.KindDiskFull), KindDiskFull.String(), machine.KindDiskFull.String())
	check("KindStorage", uint8(KindStorage), uint8(machine.KindStorage), KindStorage.String(), machine.KindStorage.String())
	check("KindDurabilityFailed", uint8(KindDurabilityFailed), uint8(machine.KindDurabilityFailed), KindDurabilityFailed.String(), machine.KindDurabilityFailed.String())
	check("KindFinalExists", uint8(KindFinalExists), uint8(machine.KindFinalExists), KindFinalExists.String(), machine.KindFinalExists.String())
	check("KindLinkLost", uint8(KindLinkLost), uint8(machine.KindLinkLost), KindLinkLost.String(), machine.KindLinkLost.String())
	check("KindLinkClosed", uint8(KindLinkClosed), uint8(machine.KindLinkClosed), KindLinkClosed.String(), machine.KindLinkClosed.String())
	check("KindLinkStalled", uint8(KindLinkStalled), uint8(machine.KindLinkStalled), KindLinkStalled.String(), machine.KindLinkStalled.String())
	check("KindMailboxOverflow", uint8(KindMailboxOverflow), uint8(machine.KindMailboxOverflow), KindMailboxOverflow.String(), machine.KindMailboxOverflow.String())
	check("KindResumeDecisionTimeout", uint8(KindResumeDecisionTimeout), uint8(machine.KindResumeDecisionTimeout), KindResumeDecisionTimeout.String(), machine.KindResumeDecisionTimeout.String())
	check("KindQueueFull", uint8(KindQueueFull), uint8(machine.KindQueueFull), KindQueueFull.String(), machine.KindQueueFull.String())
	check("KindQueueTimeout", uint8(KindQueueTimeout), uint8(machine.KindQueueTimeout), KindQueueTimeout.String(), machine.KindQueueTimeout.String())
	check("KindQueueRemoved", uint8(KindQueueRemoved), uint8(machine.KindQueueRemoved), KindQueueRemoved.String(), machine.KindQueueRemoved.String())
	check("KindAlreadyRequested", uint8(KindAlreadyRequested), uint8(machine.KindAlreadyRequested), KindAlreadyRequested.String(), machine.KindAlreadyRequested.String())
	check("KindClosingConnection", uint8(KindClosingConnection), uint8(machine.KindClosingConnection), KindClosingConnection.String(), machine.KindClosingConnection.String())
	check("KindSizeChanged", uint8(KindSizeChanged), uint8(machine.KindSizeChanged), KindSizeChanged.String(), machine.KindSizeChanged.String())
	check("KindHeld", uint8(KindHeld), uint8(machine.KindHeld), KindHeld.String(), machine.KindHeld.String())
	check("RetryNever", uint8(RetryNever), uint8(machine.RetryNever), RetryNever.String(), machine.RetryNever.String())
	check("RetryResumable", uint8(RetryResumable), uint8(machine.RetryResumable), RetryResumable.String(), machine.RetryResumable.String())
	check("RetryAfterDelay", uint8(RetryAfterDelay), uint8(machine.RetryAfterDelay), RetryAfterDelay.String(), machine.RetryAfterDelay.String())
	check("IntegritySizeOnly", uint8(IntegritySizeOnly), uint8(machine.IntegritySizeOnly), IntegritySizeOnly.String(), machine.IntegritySizeOnly.String())
	check("IntegrityCRC32Filename", uint8(IntegrityCRC32Filename), uint8(machine.IntegrityCRC32Filename), IntegrityCRC32Filename.String(), machine.IntegrityCRC32Filename.String())
	check("IntegrityMD5BotSupplied", uint8(IntegrityMD5BotSupplied), uint8(machine.IntegrityMD5BotSupplied), IntegrityMD5BotSupplied.String(), machine.IntegrityMD5BotSupplied.String())
	check("IntegritySHA256HostSupplied", uint8(IntegritySHA256HostSupplied), uint8(machine.IntegritySHA256HostSupplied), IntegritySHA256HostSupplied.String(), machine.IntegritySHA256HostSupplied.String())
	check("PublicationNameUnconfirmed", uint8(PublicationNameUnconfirmed), uint8(machine.PublicationNameUnconfirmed), PublicationNameUnconfirmed.String(), machine.PublicationNameUnconfirmed.String())
	check("PublicationNameDurabilityUnknown", uint8(PublicationNameDurabilityUnknown), uint8(machine.PublicationNameDurabilityUnknown), PublicationNameDurabilityUnknown.String(), machine.PublicationNameDurabilityUnknown.String())
	check("PublicationDurable", uint8(PublicationDurable), uint8(machine.PublicationDurable), PublicationDurable.String(), machine.PublicationDurable.String())
	check("TerminalNone", uint8(TerminalNone), uint8(machine.TerminalNone), TerminalNone.String(), machine.TerminalNone.String())
	check("TerminalCompleted", uint8(TerminalCompleted), uint8(machine.TerminalCompleted), TerminalCompleted.String(), machine.TerminalCompleted.String())
	check("TerminalFailed", uint8(TerminalFailed), uint8(machine.TerminalFailed), TerminalFailed.String(), machine.TerminalFailed.String())
	check("TerminalCancelled", uint8(TerminalCancelled), uint8(machine.TerminalCancelled), TerminalCancelled.String(), machine.TerminalCancelled.String())
	check("TerminalEndedUnverified", uint8(TerminalEndedUnverified), uint8(machine.TerminalEndedUnverified), TerminalEndedUnverified.String(), machine.TerminalEndedUnverified.String())
	check("StageNone", uint8(StageNone), uint8(machine.LedgerNone), StageNone.String(), machine.LedgerNone.String())
	check("StageClaimed", uint8(StageClaimed), uint8(machine.LedgerClaimed), StageClaimed.String(), machine.LedgerClaimed.String())
	check("StageIntentDurable", uint8(StageIntentDurable), uint8(machine.LedgerIntentDurable), StageIntentDurable.String(), machine.LedgerIntentDurable.String())
	check("StagePublishInFlight", uint8(StagePublishInFlight), uint8(machine.LedgerPublishInFlight), StagePublishInFlight.String(), machine.LedgerPublishInFlight.String())
	check("StagePublishUnknown", uint8(StagePublishUnknown), uint8(machine.LedgerPublishUnknown), StagePublishUnknown.String(), machine.LedgerPublishUnknown.String())
	check("StagePublished", uint8(StagePublished), uint8(machine.LedgerPublished), StagePublished.String(), machine.LedgerPublished.String())
	check("StageCleaned", uint8(StageCleaned), uint8(machine.LedgerCleaned), StageCleaned.String(), machine.LedgerCleaned.String())
	check("HeldNone", uint8(HeldNone), uint8(store.HeldNone), HeldNone.String(), store.HeldNone.String())
	check("HeldOrphan", uint8(HeldOrphan), uint8(store.HeldOrphan), HeldOrphan.String(), store.HeldOrphan.String())
	check("HeldCorruptSidecar", uint8(HeldCorruptSidecar), uint8(store.HeldCorruptSidecar), HeldCorruptSidecar.String(), store.HeldCorruptSidecar.String())
	check("HeldUnknownVersion", uint8(HeldUnknownVersion), uint8(store.HeldUnknownVersion), HeldUnknownVersion.String(), store.HeldUnknownVersion.String())
	check("HeldShorterThanCheckpoint", uint8(HeldShorterThanCheckpoint), uint8(store.HeldShorterThanCheckpoint), HeldShorterThanCheckpoint.String(), store.HeldShorterThanCheckpoint.String())
	check("HeldLongerThanSize", uint8(HeldLongerThanSize), uint8(store.HeldLongerThanSize), HeldLongerThanSize.String(), store.HeldLongerThanSize.String())
	check("HeldIdentityMismatch", uint8(HeldIdentityMismatch), uint8(store.HeldIdentityMismatch), HeldIdentityMismatch.String(), store.HeldIdentityMismatch.String())
	check("HeldBusy", uint8(HeldBusy), uint8(store.HeldBusy), HeldBusy.String(), store.HeldBusy.String())
	check("HeldUnexpectedLinks", uint8(HeldUnexpectedLinks), uint8(store.HeldUnexpectedLinks), HeldUnexpectedLinks.String(), store.HeldUnexpectedLinks.String())
	check("HeldPublicationUnknown", uint8(HeldPublicationUnknown), uint8(store.HeldPublicationUnknown), HeldPublicationUnknown.String(), store.HeldPublicationUnknown.String())
	check("HeldFinalConflict", uint8(HeldFinalConflict), uint8(store.HeldFinalConflict), HeldFinalConflict.String(), store.HeldFinalConflict.String())
	check("HeldPartialMissing", uint8(HeldPartialMissing), uint8(store.HeldPartialMissing), HeldPartialMissing.String(), store.HeldPartialMissing.String())
	check("HeldNotRegular", uint8(HeldNotRegular), uint8(store.HeldNotRegular), HeldNotRegular.String(), store.HeldNotRegular.String())
	check("HeldForeignOwner", uint8(HeldForeignOwner), uint8(store.HeldForeignOwner), HeldForeignOwner.String(), store.HeldForeignOwner.String())
	check("CancelAccepted", uint8(CancelAccepted), uint8(machine.CancelAccepted), CancelAccepted.String(), machine.CancelAccepted.String())
	check("CancelTooLate", uint8(CancelTooLate), uint8(machine.CancelTooLate), CancelTooLate.String(), machine.CancelTooLate.String())
	check("CancelAlreadyFinished", uint8(CancelAlreadyFinished), uint8(machine.CancelAlreadyFinished), CancelAlreadyFinished.String(), machine.CancelAlreadyFinished.String())
	check("ConflictFail", uint8(ConflictFail), uint8(store.ConflictFail), ConflictFail.String(), store.ConflictFail.String())
	check("ConflictRename", uint8(ConflictRename), uint8(store.ConflictRename), ConflictRename.String(), store.ConflictRename.String())
}

// No internal value lacks a root constant: the value after each type's last
// root constant is unknown to the internal type as well.
func TestEnumsComplete(t *testing.T) {
	for _, s := range []string{
		(KindTooSlow + 1).String(),
		(RetryAfterDelay + 1).String(),
		(IntegritySHA256HostSupplied + 1).String(),
		(PublicationDurable + 1).String(),
		(TerminalEndedUnverified + 1).String(),
		(StageCleaned + 1).String(),
		(HeldForeignOwner + 1).String(),
		(CancelAlreadyFinished + 1).String(),
		(ConflictRename + 1).String(),
	} {
		if !strings.HasPrefix(s, "unknown ") {
			t.Errorf("an internal value has no root constant: %q", s)
		}
	}
}
