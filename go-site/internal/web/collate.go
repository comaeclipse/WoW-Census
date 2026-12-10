package web

import (
	"sync"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// jsCmp is Js.php js_cmp: an en-US collator compare, as PHP's Collator('en-US') does it.
var collators = sync.Pool{New: func() any { return collate.New(language.AmericanEnglish) }}

func jsCmp(a, b string) int {
	c := collators.Get().(*collate.Collator)
	defer collators.Put(c)
	return c.CompareString(a, b)
}

func jsLess(a, b string) bool { return jsCmp(a, b) < 0 }
