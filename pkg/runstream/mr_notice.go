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
	// mergeRequestNoticeTTL is how long a notice stays claimed. It is longer
	// than most merge requests stay open; one that outlives it gets the notice
	// again on its next push or command, which reads as a reminder.
	mergeRequestNoticeTTL = 90 * 24 * time.Hour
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

type mergeRequestNoticeRecord struct {
	MergeRequestNotice
	Host      string    `json:"host"`
	ClaimedAt time.Time `json:"claimedAt"`
}

// ClaimMergeRequestNotice records that the caller is posting notice. It
// returns false when the notice was already claimed, so the caller does not
// post it again.
func (s *Stream) ClaimMergeRequestNotice(notice MergeRequestNotice) (bool, error) {
	if s.noticeKV == nil {
		return false, errMergeRequestNoticeStoreUnavailable
	}
	host, _ := os.Hostname()
	value, err := json.Marshal(mergeRequestNoticeRecord{
		MergeRequestNotice: notice,
		Host:               host,
		ClaimedAt:          time.Now().UTC(),
	})
	if err != nil {
		return false, fmt.Errorf("could not encode merge request notice claim: %w", err)
	}
	if _, err := s.noticeKV.Create(notice.key(), value); err != nil {
		if errors.Is(err, nats.ErrKeyExists) {
			return false, nil
		}
		return false, fmt.Errorf("could not record merge request notice: %w", err)
	}
	return true, nil
}

// ReleaseMergeRequestNotice gives up a claim whose comment could not be
// posted, so the next event posts it instead.
func (s *Stream) ReleaseMergeRequestNotice(notice MergeRequestNotice) error {
	if s.noticeKV == nil {
		return errMergeRequestNoticeStoreUnavailable
	}
	if err := s.noticeKV.Delete(notice.key()); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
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
