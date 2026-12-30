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

// Lock records which merge request holds a runner workspace.
type Lock struct {
	// Holder distinguishes an MR's apply lock from its exclusive no-change merge.
	Holder          string    `json:"holder"`
	Project         string    `json:"project,omitempty"`
	MergeRequestIID int       `json:"merge_request_iid,omitempty"`
	CommitSHA       string    `json:"commit_sha,omitempty"`
	AcquiredAt      time.Time `json:"acquired_at"`
	// Attempt names the TFBuddy attempt of the merge request, an apply or a
	// merge, that took the lock or last relied on it. An attempt that took
	// a lock and then gives up releases it only while it is still its own,
	// so it never frees a lock another attempt of the same merge request
	// still needs.
	Attempt string `json:"attempt,omitempty"`
}

// MRHolder is the holder of an apply lock, reusable by the MR's apply retries.
func MRHolder(project string, iid int) string {
	return fmt.Sprintf("mr:%s!%d", project, iid)
}

// MergeHolder reserves a workspace exclusively for a no-change merge. Use a
// distinct holder, not just a new JSON field: older workers must not mistake
// the reservation for an apply lock they can reuse during a rolling upgrade.
func MergeHolder(project string, iid int) string {
	return fmt.Sprintf("merge:%s!%d", project, iid)
}

func (l Lock) IsMergeReservation() bool {
	return strings.HasPrefix(l.Holder, "merge:")
}

// IsMergeRequest reports whether a merge request holds the lock.
func (l Lock) IsMergeRequest() bool {
	return (strings.HasPrefix(l.Holder, "mr:") || l.IsMergeReservation()) && l.Project != "" && l.MergeRequestIID > 0
}

// LockStore keeps runner workspace locks. Create is atomic, and Update and
// Delete only change the revision they read.
type LockStore interface {
	// Get returns nil when the workspace is free.
	Get(org, workspace string) (*Lock, uint64, error)
	// Create returns false when someone holds the workspace.
	Create(org, workspace string, lock Lock) (bool, error)
	// Update replaces the lock, and returns false if it changed or was
	// released since revision.
	Update(org, workspace string, lock Lock, revision uint64) (bool, error)
	// Delete fails if the lock changed since revision.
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

// NewNATSLockStore binds the RUNNER_LOCKS bucket, creating it if needed.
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

func (s *natsLockStore) Update(org, workspace string, lock Lock, revision uint64) (bool, error) {
	key, err := lockKey(org, workspace)
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(lock)
	if err != nil {
		return false, err
	}
	if _, err := s.kv.Update(key, b, revision); err != nil {
		// The key's last revision is not revision: the lock changed or was
		// released.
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

// UnavailableLockStore fails every call, so applies are refused rather than
// run unlocked.
type UnavailableLockStore struct {
	Err error
}

func (s UnavailableLockStore) Get(string, string) (*Lock, uint64, error) {
	return nil, 0, s.Err
}

func (s UnavailableLockStore) Create(string, string, Lock) (bool, error) {
	return false, s.Err
}

func (s UnavailableLockStore) Update(string, string, Lock, uint64) (bool, error) {
	return false, s.Err
}

func (s UnavailableLockStore) Delete(string, string, uint64) error {
	return s.Err
}
