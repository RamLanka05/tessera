package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"tessera/backend/internal/raft"
	"tessera/backend/internal/storage"
)

// configReader is the only thing the test needs from a store, so we don't
// have to guess the concrete type NewPostgresStore returns.
type configReader interface {
	GetConfig(key string) ([]byte, error)
}

type testCluster struct {
	net     *raft.InprocNetwork
	nodes   []*raft.RaftNode // nodes[i] has ID i+1
	readers []configReader   // readers[i] reads node i's own database
}

func newTestCluster(t *testing.T, size int) *testCluster {
	t.Helper()

	dsnFmt := os.Getenv("TESSERA_TEST_DSN_FMT")
	if dsnFmt == "" {
		t.Skip("set TESSERA_TEST_DSN_FMT, e.g. postgres://user:pass@localhost:5432/tessera_%d?sslmode=disable")
	}

	peers := make([]uint64, size)
	for i := range peers {
		peers[i] = uint64(i + 1)
	}

	c := &testCluster{net: &raft.InprocNetwork{}}
	var fsms []*raft.FSM

	// One database per node, otherwise every write lands 3x in the same DB
	// and the test proves nothing. OpenWithMigrations applies the schema.
	for _, id := range peers {
		db, err := storage.OpenWithMigrations(fmt.Sprintf(dsnFmt, id))
		if err != nil {
			t.Fatalf("node %d database: %v", id, err)
		}
		t.Cleanup(func() { db.Close() })

		store := storage.NewPostgresStore(db)
		c.readers = append(c.readers, store)
		fsms = append(fsms, raft.NewFSM(store))
	}

	// Register every inbox BEFORE starting any node, so early
	// messages aren't dropped for an unknown destination.
	transports := make(map[uint64]raft.Transport)
	for _, id := range peers {
		transports[id] = c.net.Register(id)
	}

	for i, id := range peers {
		c.nodes = append(c.nodes, raft.NewRaftNode(id, peers, transports[id], fsms[i]))
	}
	for _, n := range c.nodes {
		go n.Run()
	}
	return c
}

// waitForLeader blocks until all nodes agree on one leader.
func (c *testCluster) waitForLeader(t *testing.T, timeout time.Duration) *raft.RaftNode {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var leader uint64
		agreed := true
		for _, n := range c.nodes {
			l := n.Leader()
			if l == 0 || (leader != 0 && l != leader) {
				agreed = false
				break
			}
			leader = l
		}
		if agreed {
			return c.nodes[leader-1]
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no stable leader elected before timeout")
	return nil
}

// waitForConfig polls one node's store until the key appears.
func waitForConfig(t *testing.T, r configReader, node int, key string, timeout time.Duration) []byte {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if val, err := r.GetConfig(key); err == nil {
			return val
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("node %d never applied key %q", node, key)
	return nil
}

func TestThreeNodeReplication(t *testing.T) {
	c := newTestCluster(t, 3)
	leader := c.waitForLeader(t, 10*time.Second)

	// Unique key so reruns don't collide with old data in the DBs.
	key := fmt.Sprintf("test-key-%d", time.Now().UnixNano())
	cmd := raft.Command{
		Op:          raft.OpCreate,
		ConfigKey:   key,
		ConfigValue: map[string]any{"feature": "on"},
		Author:      "test",
		Message:     "replication test",
	}
	data, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err := leader.Propose(data); err != nil {
		t.Fatalf("propose: %v", err)
	}

	first := waitForConfig(t, c.readers[0], 1, key, 10*time.Second)
	for i := 1; i < len(c.readers); i++ {
		got := waitForConfig(t, c.readers[i], i+1, key, 10*time.Second)
		if !bytes.Equal(first, got) {
			t.Errorf("node %d has %s, node 1 has %s", i+1, got, first)
		}
	}
}