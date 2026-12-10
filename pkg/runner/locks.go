package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// LockBucket is the NATS KV bucket that holds runner workspace locks.
const LockBucket = "RUNNER_LOCKS"

// Lock records who holds a runner workspace. A merge request that applies a
// workspace holds it until the merge request merges or closes, or until
// `tfc unlock` releases it, exactly like a tfbuddylock-<iid> tag on a
// Terraform Cloud workspace.
type Lock struct {
	// Holder is "mr:<project>!<iid>" for a merge request.
	Holder          string    `json:"holder"`
	Project         string    `json:"project,omitempty"`
	MergeRequestIID int       `json:"merge_request_iid,omitempty"`
	CommitSHA       string    `json:"commit_sha,omitempty"`
	AcquiredAt      time.Time `json:"acquired_at"`
}

// MRHolder is the Holder of a lock held by a merge request.
func MRHolder(project string, iid int) string {
	return fmt.Sprintf("mr:%s!%d", project, iid)
}

// IsMergeRequest reports whether a merge request holds the lock.
func (l Lock) IsMergeRequest() bool {
	return strings.HasPrefix(l.Holder, "mr:") && l.Project != "" && l.MergeRequestIID > 0
}

// LockStore keeps runner workspace locks. Create is atomic, and Delete with a
// revision only deletes the lock that revision read, so two merge requests
// can never both hold a workspace (tag locks in Terraform Cloud can only
// detect that after the fact).
type LockStore interface {
	// Get returns the lock on a workspace and its revision, or nil when the
	// workspace is free.
	Get(org, workspace string) (*Lock, uint64, error)
	// Create takes a free workspace. It returns false when someone holds it.
	Create(org, workspace string, lock Lock) (bool, error)
	// Delete releases the lock read at revision. It fails if the lock
	// changed since.
	Delete(org, workspace string, revision uint64) error
}

var lockKeyPart = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func lockKey(org, workspace string) (string, error) {
	if !lockKeyPart.MatchString(org) || !lockKeyPart.MatchString(workspace) {
		return "", fmt.Errorf("cannot lock %s/%s: only letters, digits, - and _ are allowed", org, workspace)
	}
	return org + "." + workspace, nil
}

type natsLockStore struct {
	kv nats.KeyValue
}

// NewNATSLockStore binds the RUNNER_LOCKS bucket, creating it if needed. It
// is only called when runner mode is on, so TFBuddy without runner mode
// creates no new NATS objects. Locks have no TTL: they live until released.
func NewNATSLockStore(js nats.JetStreamContext) (LockStore, error) {
	kv, err := js.KeyValue(LockBucket)
	if errors.Is(err, nats.ErrBucketNotFound) {
		kv, err = js.CreateKeyValue(&nats.KeyValueConfig{
			Bucket:      LockBucket,
			Description: "Runner mode workspace locks held by merge requests",
			History:     5,
			Storage:     nats.FileStorage,
			Replicas:    1,
		})
	}
	if err != nil {
		return nil, fmt.Errorf("could not set up the %s bucket: %w", LockBucket, err)
	}
	return &natsLockStore{kv: kv}, nil
}

func (s *natsLockStore) Get(org, workspace string) (*Lock, uint64, error) {
	key, err := lockKey(org, workspace)
	if err != nil {
		return nil, 0, err
	}
	entry, err := s.kv.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	lock := &Lock{}
	if err := json.Unmarshal(entry.Value(), lock); err != nil || lock.Holder == "" {
		// An unreadable lock is not a free workspace.
		return nil, 0, fmt.Errorf("the runner lock on %s/%s is unreadable", org, workspace)
	}
	return lock, entry.Revision(), nil
}

func (s *natsLockStore) Create(org, workspace string, lock Lock) (bool, error) {
	key, err := lockKey(org, workspace)
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(lock)
	if err != nil {
		return false, err
	}
	if _, err := s.kv.Create(key, b); err != nil {
		if errors.Is(err, nats.ErrKeyExists) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *natsLockStore) Delete(org, workspace string, revision uint64) error {
	key, err := lockKey(org, workspace)
	if err != nil {
		return err
	}
	return s.kv.Delete(key, nats.LastRevision(revision))
}

// UnavailableLockStore fails every call with err. TFBuddy uses it when the
// lock bucket cannot be set up, so runner plans still work and runner
// applies are refused rather than run unlocked.
type UnavailableLockStore struct {
	Err error
}

func (s UnavailableLockStore) Get(string, string) (*Lock, uint64, error) {
	return nil, 0, s.Err
}

func (s UnavailableLockStore) Create(string, string, Lock) (bool, error) {
	return false, s.Err
}

func (s UnavailableLockStore) Delete(string, string, uint64) error {
	return s.Err
}
