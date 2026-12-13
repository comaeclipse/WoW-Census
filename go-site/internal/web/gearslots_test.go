package web

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// randomGear builds a packed gear page with repeated items across slots,
// duplicate items within one row, rows wearing nothing, out-of-range slots and
// two dictionary entries sharing an item id.
func randomGear(rng *rand.Rand, rows, items int) *store.GearPacked {
	p := &store.GearPacked{}
	for i := 0; i < items; i++ {
		id := int64(1000 + i)
		if i%97 == 5 {
			id = int64(1000 + i - 1)
		}
		q := rng.Intn(6) - 1
		icon := ""
		if i%3 != 0 {
			icon = fmt.Sprintf("icon_%d", i)
		}
		p.Items = append(p.Items, store.GearItem{ID: id, Name: fmt.Sprintf("Item %05d", i), Quality: q, Icon: icon})
	}
	for r := 0; r < rows; r++ {
		var row store.GearRow
		k := rng.Intn(20)
		if r%50 == 0 {
			k = 0
		}
		for j := 0; j < k; j++ {
			slot := int32(rng.Intn(22))
			if rng.Intn(40) == 0 {
				slot = 300
			}
			row.Slots = append(row.Slots, slot)
			row.Items = append(row.Items, int32(rng.Intn(items)))
		}
		for j := 0; j < k-rng.Intn(3) && j < k; j++ {
			row.Enchants = append(row.Enchants, int32(rng.Intn(2)))
		}
		p.Rows = append(p.Rows, row)
	}
	return p
}

// Every slot's first items have distinct counts or names, so the order
// compared here is the sort's, not map iteration order.
func TestGearSlotsPackedMatchesRecords(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		p := randomGear(rng, 50+rng.Intn(3000), 5+rng.Intn(400))
		want, err := json.Marshal(gearSlots(foreverGearRecords(p)))
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(gearSlotsPacked(p))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("seed %d:\nwant %s\n got %s", seed, want, got)
		}
	}
}

func TestGearSlotsPackedRetailScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale")
	}
	p := randomGear(rand.New(rand.NewSource(7)), 76829, 29632)
	start := time.Now()
	gearSlotsPacked(p)
	packed := time.Since(start)
	start = time.Now()
	gearSlots(foreverGearRecords(p))
	t.Logf("76,829 rows: one pass %s, records + 17 passes %s", packed, time.Since(start))
}
