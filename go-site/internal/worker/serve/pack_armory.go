package serve

import (
	"strconv"
	"strings"
)

// Inspect gear JSON fields arrive as numbers or strings.

func inspectGearSlot(v any) int32 {
	switch x := v.(type) {
	case float64:
		n := int32(x)
		if n >= 1 && n <= 19 {
			return n
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil && n >= 1 && n <= 19 {
			return int32(n)
		}
		if n, ok := gearSlotNo[strings.ToUpper(strings.TrimSpace(x))]; ok {
			return n
		}
	}
	return 0
}

func inspectGearInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

func inspectGearQuality(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case string:
		if strings.TrimSpace(x) != "" {
			return qualityOf(x), true
		}
	}
	return 0, false
}

func inspectGearEnchant(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != "" && x != "0"
	case nil:
		return false
	}
	return true
}
