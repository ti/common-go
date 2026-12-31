package snowflake

import (
	"fmt"
	"math"
	"testing"

	"github.com/bwmarrin/snowflake"
)

// Every pod of every region has a node. A pod whose hash and region came to more
// than 1023 had none, and its ID was always 0.
func TestEveryPodHasANode(t *testing.T) {
	for _, region := range []int{1, 2, 9, 10, 11, 4711, math.MaxInt} {
		numbers := map[int64]int64{}
		for number := range int64(MaxNodeNumber + 1) {
			got := regionNode(region, number)
			if _, err := snowflake.NewNode(got); err != nil {
				t.Fatalf("REGION_ID=%d, number %d: %v", region, number, err)
			}
			if other, taken := numbers[got]; taken {
				t.Fatalf("REGION_ID=%d: the numbers %d and %d are both node %d", region, other, number, got)
			}
			numbers[got] = number
			// What was a node before is the same node now: the ids of a pod that
			// works do not change.
			if region <= 10 {
				if sum := int64(region)*NodesPerRegion + number; sum <= MaxNodeNumber && got != sum {
					t.Fatalf("REGION_ID=%d, number %d: node %d, want %d as before", region, number, got, sum)
				}
			}
		}
	}
	for i := range 1000 {
		if n := getHostHashNumber(fmt.Sprintf("api-7d9f8b6c5-x%04x", i)); n < 0 || n > MaxNodeNumber {
			t.Fatalf("the hash of a name is %d", n)
		}
	}
}
