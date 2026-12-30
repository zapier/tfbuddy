package runner

import (
	"fmt"
	"net"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testJetStream(t *testing.T) nats.JetStreamContext {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	srv := natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)
	addr, ok := srv.Addr().(*net.TCPAddr)
	require.True(t, ok)
	nc, err := nats.Connect(fmt.Sprintf("nats://127.0.0.1:%d", addr.Port))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	require.NoError(t, err)
	return js
}

func mrLock(iid int) Lock {
	return Lock{
		Holder:          MRHolder("example/terraform", iid),
		Project:         "example/terraform",
		MergeRequestIID: iid,
		CommitSHA:       testSHA,
		AcquiredAt:      time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
	}
}

func TestNATSLockStore(t *testing.T) {
	js := testJetStream(t)
	store, err := NewNATSLockStore(js)
	require.NoError(t, err)

	held, rev, err := store.Get("zapier", exampleWS)
	require.NoError(t, err)
	assert.Nil(t, held, "a new workspace is free")
	assert.Zero(t, rev)

	created, err := store.Create("zapier", exampleWS, mrLock(1))
	require.NoError(t, err)
	assert.True(t, created)

	created, err = store.Create("zapier", exampleWS, mrLock(2))
	require.NoError(t, err)
	assert.False(t, created, "a held workspace cannot be taken")

	held, rev, err = store.Get("zapier", exampleWS)
	require.NoError(t, err)
	require.NotNil(t, held)
	assert.Equal(t, "mr:example/terraform!1", held.Holder)
	assert.True(t, held.IsMergeRequest())
	assert.Equal(t, 1, held.MergeRequestIID)

	relied := mrLock(1)
	relied.Attempt = "attempt-2"
	updated, err := store.Update("zapier", exampleWS, relied, rev+5)
	require.NoError(t, err)
	assert.False(t, updated, "an update for a revision that is not the current one changes nothing")
	updated, err = store.Update("zapier", exampleWS, relied, rev)
	require.NoError(t, err)
	assert.True(t, updated)
	held, newRev, err := store.Get("zapier", exampleWS)
	require.NoError(t, err)
	require.NotNil(t, held)
	assert.Equal(t, "attempt-2", held.Attempt)
	assert.Error(t, store.Delete("zapier", exampleWS, rev), "a delete for the revision before an update fails")
	rev = newRev

	assert.Error(t, store.Delete("zapier", exampleWS, rev+5), "a delete for a revision that is not the current one fails")
	require.NoError(t, store.Delete("zapier", exampleWS, rev))

	updated, err = store.Update("zapier", exampleWS, relied, rev)
	require.NoError(t, err)
	assert.False(t, updated, "a released lock is not updated")

	held, _, err = store.Get("zapier", exampleWS)
	require.NoError(t, err)
	assert.Nil(t, held, "a released workspace is free")

	created, err = store.Create("zapier", exampleWS, mrLock(2))
	require.NoError(t, err)
	assert.True(t, created, "a released workspace can be taken again")

	again, err := NewNATSLockStore(js)
	require.NoError(t, err)
	held, _, err = again.Get("zapier", exampleWS)
	require.NoError(t, err)
	require.NotNil(t, held)
	assert.Equal(t, 2, held.MergeRequestIID)

	held, _, err = store.Get("zapier", "services-example-production-us-east-1")
	require.NoError(t, err)
	assert.Nil(t, held)
}

func TestNATSLockStoreUnreadableLockIsNotFree(t *testing.T) {
	js := testJetStream(t)
	store, err := NewNATSLockStore(js)
	require.NoError(t, err)
	kv, err := js.KeyValue(LockBucket)
	require.NoError(t, err)
	_, err = kv.Put("zapier."+exampleWS, []byte("not json"))
	require.NoError(t, err)

	_, _, err = store.Get("zapier", exampleWS)
	assert.ErrorContains(t, err, "unreadable")
}

func TestLockKeyRejectsOddNames(t *testing.T) {
	_, err := lockKey("zapier", "a.b")
	assert.Error(t, err)
	_, err = lockKey("zap ier", exampleWS)
	assert.Error(t, err)
	key, err := lockKey("zapier", exampleWS)
	require.NoError(t, err)
	assert.Equal(t, "zapier."+exampleWS, key)

	assert.False(t, Lock{Holder: "external:break-glass"}.IsMergeRequest())
}
