package snowflake

import (
	"crypto/rand"
	"encoding/binary"
	"hash/fnv"
	"log/slog"
	randv2 "math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/bwmarrin/snowflake"
)

const (
	// MaxNodeNumber is the maximum node number (10 bits = 1024)
	MaxNodeNumber = 1023
	// NodesPerRegion defines how many nodes are allowed per region
	NodesPerRegion = 100
)

var (
	snowflakeNode *snowflake.Node
	initOnce      sync.Once
	initErr       error
)

func init() {
	initOnce.Do(func() {
		nodeNumber := getNodeNumber()
		regionIDStr := os.Getenv("REGION_ID")
		if regionIDStr != "" {
			regionID, err := strconv.Atoi(regionIDStr)
			if err == nil && regionID > 0 {
				nodeNumber = regionNode(regionID, nodeNumber)
			}
		}

		snowflakeNode, initErr = snowflake.NewNode(nodeNumber)
		if initErr != nil {
			// Log error instead of panic to allow graceful degradation
			slog.Warn("failed to initialize snowflake node, ID generation will fail", "node", nodeNumber, "error", initErr)
		}
	})
}

// regionNode returns the node number of a pod in a region: 100 numbers for each,
// from 100*regionID on (NodesPerRegion).
//
//	region_0: 0-99
//	region_1: 100-199
//
// The number of a pod without an ordinal in its name is a hash of the name, up to
// 1022, so it is beyond those 100 and the sum can be beyond MaxNodeNumber, where
// there is no node and ID returned 0. The sum starts again at 0 then. Pods of one
// region that had different numbers still do, which a hash into the 100 numbers of
// the region would not keep, and a sum that is a node number stays as it is: the
// ids of a pod must not change with an update of this package.
func regionNode(regionID int, nodeNumber int64) int64 {
	const nodes = MaxNodeNumber + 1
	return (int64(regionID%nodes)*NodesPerRegion + nodeNumber) % nodes
}

// ID generates a new snowflake ID.
// Returns 0 if the snowflake node failed to initialize.
func ID() int64 {
	if snowflakeNode == nil {
		if initErr != nil {
			slog.Error("snowflake not initialized", "error", initErr)
		}
		return 0
	}
	return int64(snowflakeNode.Generate())
}

// getNodeNumber get the node ID, first try to get it from the hostname, if it cannot be got,
// it will be randomly generated.
func getNodeNumber() int64 {
	hostname, err := os.Hostname()
	if err != nil {
		return getHostHashNumber("")
	}
	prefix, hostSuffix, ok := strings.CutLast(hostname, "-")
	if !ok || prefix == "" || hostSuffix == "" {
		return getHostHashNumber(hostname)
	}
	number, errInt := strconv.Atoi(hostSuffix)
	if errInt != nil {
		return getHostHashNumber(hostname)
	}
	if number > MaxNodeNumber || number < 0 {
		return getHostHashNumber(hostname)
	}
	return int64(number)
}

func getHostHashNumber(hostname string) int64 {
	if hostname == "" {
		var seed [16]byte
		if _, err := rand.Read(seed[:]); err != nil {
			slog.Warn("failed to generate random node number", "error", err)
			return 0
		}
		src := randv2.NewPCG(binary.LittleEndian.Uint64(seed[:8]), binary.LittleEndian.Uint64(seed[8:]))
		// Rand.N is a generic method (Go 1.27, https://go.dev/issue/77273);
		// previously only the top-level rand.N[Int] function supported this.
		return randv2.New(src).N(int64(MaxNodeNumber))
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(hostname))
	return int64(h.Sum32() % MaxNodeNumber)
}
