package runstream

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	// MergeRequestNoticeKvBucket records the one-off comments TFBuddy has
	// already posted on a merge request.
	MergeRequestNoticeKvBucket = "MR_NOTICES"
	// mergeRequestNoticeTTL is how long a posted notice stays recorded. It is
	// longer than most merge requests stay open; one that outlives it gets the
	// notice again on its next push or command, which reads as a reminder.
	mergeRequestNoticeTTL = 90 * 24 * time.Hour
	// mergeRequestNoticeLease is how long a claim whose comment has not been
	// confirmed as posted holds off other events. A worker that stops between
	// claiming and posting, or can neither post nor release, leaves its claim
	// behind; the first event after the lease ends takes it over and posts
	// the comment. It is longer than a comment write takes, retries included.
	mergeRequestNoticeLease = 5 * time.Minute
)

var errMergeRequestNoticeStoreUnavailable = errors.New("merge request notice store is not configured")

// NoticeRepoNotAllowed is the notice posted on a merge request in a repository
// that is not on the run allow list.
const NoticeRepoNotAllowed = "repo-not-allowed"

// MergeRequestNotice names a comment TFBuddy posts at most once on one merge
// request, whichever event or replica gets to it first.
type MergeRequestNotice struct {
	VcsProvider  string `json:"vcsProvider"`
	Project      string `json:"project"`
	MergeRequest int    `json:"mergeRequest"`
	Kind         string `json:"kind"`
}

func (n MergeRequestNotice) key() string {
	hash := sha256.Sum256([]byte(strings.Join([]string{
		n.VcsProvider, strings.ToLower(n.Project), strconv.Itoa(n.MergeRequest), n.Kind,
	}, "\x00")))
	return hex.EncodeToString(hash[:])
}

// MergeRequestNoticeLease is one event's claim on a notice. Its revision ties
// a release to that claim, so a worker whose lease ran out and was taken over
// can't release the claim, or the posted notice, that replaced it.
type MergeRequestNoticeLease struct {
	Notice   MergeRequestNotice
	Revision uint64
}

type mergeRequestNoticeRecord struct {
	MergeRequestNotice
	// Posted is set once the comment is on the merge request. Until then the
	// record is a lease that expires after mergeRequestNoticeLease.
	Posted    bool      `json:"posted"`
	Host      string    `json:"host"`
	ClaimedAt time.Time `json:"claimedAt"`
}

func encodeMergeRequestNotice(notice MergeRequestNotice, posted bool) ([]byte, error) {
	host, _ := os.Hostname()
	value, err := json.Marshal(mergeRequestNoticeRecord{
		MergeRequestNotice: notice,
		Posted:             posted,
		Host:               host,
		ClaimedAt:          time.Now().UTC(),
	})
	if err != nil {
		return nil, fmt.Errorf("could not encode merge request notice: %w", err)
	}
	return value, nil
}

// ClaimMergeRequestNotice takes a lease on posting notice. It returns false
// when the notice was already posted, or another event holds a lease that has
// not run out, so the caller does not post it. After posting, the caller
// confirms the notice with ConfirmMergeRequestNotice, or gives the lease up
// with ReleaseMergeRequestNotice if posting failed.
func (s *Stream) ClaimMergeRequestNotice(notice MergeRequestNotice) (MergeRequestNoticeLease, bool, error) {
	if s.noticeKV == nil {
		return MergeRequestNoticeLease{}, false, errMergeRequestNoticeStoreUnavailable
	}
	value, err := encodeMergeRequestNotice(notice, false)
	if err != nil {
		return MergeRequestNoticeLease{}, false, err
	}
	key := notice.key()
	// Two attempts: the record can be released or expire between the Create
	// that finds it and the Get that reads it.
	for attempt := 0; attempt < 2; attempt++ {
		revision, err := s.noticeKV.Create(key, value)
		if err == nil {
			return MergeRequestNoticeLease{Notice: notice, Revision: revision}, true, nil
		}
		if !errors.Is(err, nats.ErrKeyExists) {
			return MergeRequestNoticeLease{}, false, fmt.Errorf("could not record merge request notice: %w", err)
		}
		entry, err := s.noticeKV.Get(key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return MergeRequestNoticeLease{}, false, fmt.Errorf("could not read merge request notice: %w", err)
		}
		var record mergeRequestNoticeRecord
		// An unreadable record is treated as an expired lease, so the notice
		// is posted rather than lost.
		if json.Unmarshal(entry.Value(), &record) == nil &&
			(record.Posted || time.Since(record.ClaimedAt) < mergeRequestNoticeLease) {
			return MergeRequestNoticeLease{}, false, nil
		}
		// Take the expired lease over. Update only succeeds at the revision
		// just read, so two events can't both take it.
		revision, err = s.noticeKV.Update(key, value, entry.Revision())
		if err != nil {
			if errors.Is(err, nats.ErrKeyExists) {
				return MergeRequestNoticeLease{}, false, nil
			}
			return MergeRequestNoticeLease{}, false, fmt.Errorf("could not take over merge request notice: %w", err)
		}
		return MergeRequestNoticeLease{Notice: notice, Revision: revision}, true, nil
	}
	return MergeRequestNoticeLease{}, false, nil
}

// ConfirmMergeRequestNotice records that a claimed notice was posted, so it
// is not posted again once its lease would have run out.
func (s *Stream) ConfirmMergeRequestNotice(notice MergeRequestNotice) error {
	if s.noticeKV == nil {
		return errMergeRequestNoticeStoreUnavailable
	}
	value, err := encodeMergeRequestNotice(notice, true)
	if err != nil {
		return err
	}
	if _, err := s.noticeKV.Put(notice.key(), value); err != nil {
		return fmt.Errorf("could not confirm merge request notice: %w", err)
	}
	return nil
}

// ReleaseMergeRequestNotice gives up a lease whose comment could not be
// posted, so the next event posts it instead of waiting for the lease to end.
// It only deletes the record the lease wrote: once another event has taken
// the lease over or confirmed the notice, releasing does nothing.
func (s *Stream) ReleaseMergeRequestNotice(lease MergeRequestNoticeLease) error {
	if s.noticeKV == nil {
		return errMergeRequestNoticeStoreUnavailable
	}
	err := s.noticeKV.Delete(lease.Notice.key(), nats.LastRevision(lease.Revision))
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyExists) {
		return fmt.Errorf("could not release merge request notice: %w", err)
	}
	return nil
}

func configureMergeRequestNoticeKVStore(js nats.JetStreamContext) (nats.KeyValue, error) {
	cfg := &nats.KeyValueConfig{
		Bucket:      MergeRequestNoticeKvBucket,
		Description: "One-off comments TFBuddy has posted on a merge request, so it does not post them again",
		TTL:         mergeRequestNoticeTTL,
		Storage:     nats.FileStorage,
		Replicas:    1,
	}

	for store := range js.KeyValueStores() {
		if store.Bucket() == cfg.Bucket {
			return js.KeyValue(cfg.Bucket)
		}
	}
	return js.CreateKeyValue(cfg)
}
