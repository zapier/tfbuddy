package runstream

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

func TestClaimMergeRequestNotice(t *testing.T) {
	_, url := startTestNATS(t)
	nc := testConnect(t, url)
	defer nc.Close()
	js := testGetJetstreamContext(t, nc)

	kv, err := configureMergeRequestNoticeKVStore(js)
	require.NoError(t, err)
	s := &Stream{js: js, noticeKV: kv}

	notice := MergeRequestNotice{
		VcsProvider:  "gitlab",
		Project:      "group/legacy-infra",
		MergeRequest: 42,
		Kind:         NoticeRepoNotAllowed,
	}

	claimed, err := s.ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.True(t, claimed, "first claim")

	claimed, err = s.ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.False(t, claimed, "another event must not post the notice while the first one holds its lease")

	require.NoError(t, s.ConfirmMergeRequestNotice(notice))
	claimed, err = s.ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.False(t, claimed, "a later push or command on the same merge request must not post the notice again")

	sameRepoOtherCase := notice
	sameRepoOtherCase.Project = "Group/Legacy-Infra"
	claimed, err = s.ClaimMergeRequestNotice(sameRepoOtherCase)
	require.NoError(t, err)
	require.False(t, claimed, "repository paths are case-insensitive")

	otherMR := notice
	otherMR.MergeRequest = 43
	claimed, err = s.ClaimMergeRequestNotice(otherMR)
	require.NoError(t, err)
	require.True(t, claimed, "another merge request gets its own notice")

	otherProvider := notice
	otherProvider.VcsProvider = "github"
	claimed, err = s.ClaimMergeRequestNotice(otherProvider)
	require.NoError(t, err)
	require.True(t, claimed, "the same path on another provider is another repository")

	// Another replica starting up binds to the same bucket and sees the claims.
	kv2, err := configureMergeRequestNoticeKVStore(js)
	require.NoError(t, err)
	claimed, err = (&Stream{js: js, noticeKV: kv2}).ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.False(t, claimed)

	// A released claim, after a comment that could not be posted, lets the
	// next event post it.
	require.NoError(t, s.ReleaseMergeRequestNotice(notice))
	claimed, err = s.ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.True(t, claimed, "a released notice can be claimed again")

	// Releasing a notice that was never claimed is not an error.
	never := notice
	never.MergeRequest = 99
	require.NoError(t, s.ReleaseMergeRequestNotice(never))
}

// writeNoticeRecord stores a notice record as if it had been written at
// claimedAt.
func writeNoticeRecord(t *testing.T, kv nats.KeyValue, notice MergeRequestNotice, posted bool, claimedAt time.Time) {
	t.Helper()
	value, err := json.Marshal(mergeRequestNoticeRecord{MergeRequestNotice: notice, Posted: posted, ClaimedAt: claimedAt})
	require.NoError(t, err)
	_, err = kv.Put(notice.key(), value)
	require.NoError(t, err)
}

// A worker that stopped between claiming a notice and posting it must not
// suppress the notice until the record expires: once its lease runs out, the
// next event takes it over, and only one event can.
func TestClaimMergeRequestNoticeTakesOverAnExpiredLease(t *testing.T) {
	_, url := startTestNATS(t)
	nc := testConnect(t, url)
	defer nc.Close()
	js := testGetJetstreamContext(t, nc)
	kv, err := configureMergeRequestNoticeKVStore(js)
	require.NoError(t, err)
	s := &Stream{js: js, noticeKV: kv}

	notice := MergeRequestNotice{VcsProvider: "gitlab", Project: "group/legacy-infra", MergeRequest: 7, Kind: NoticeRepoNotAllowed}
	expired := time.Now().Add(-mergeRequestNoticeLease - time.Minute)

	writeNoticeRecord(t, kv, notice, false, expired)
	claimed, err := s.ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.True(t, claimed, "an expired lease is taken over")
	claimed, err = s.ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.False(t, claimed, "the takeover starts a new lease, so a second event can't take it too")

	// A posted notice is not a lease, however old it is.
	writeNoticeRecord(t, kv, notice, true, expired)
	claimed, err = s.ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.False(t, claimed, "a posted notice is never posted again")

	// A record that can't be read is treated as an expired lease, so the
	// notice is posted rather than lost.
	_, err = kv.Put(notice.key(), []byte("not json"))
	require.NoError(t, err)
	claimed, err = s.ClaimMergeRequestNotice(notice)
	require.NoError(t, err)
	require.True(t, claimed)
}

func TestClaimMergeRequestNoticeWithoutStore(t *testing.T) {
	claimed, err := (&Stream{}).ClaimMergeRequestNotice(MergeRequestNotice{Project: "group/repo"})
	require.Error(t, err)
	require.False(t, claimed)
	require.Error(t, (&Stream{}).ReleaseMergeRequestNotice(MergeRequestNotice{Project: "group/repo"}))
	require.Error(t, (&Stream{}).ConfirmMergeRequestNotice(MergeRequestNotice{Project: "group/repo"}))
}
