package companion

import (
	"reflect"
	"strings"
	"testing"
)

func TestScannerStateIsNotEvidence(t *testing.T) {
	want, err := Decode([]byte(sample), "retail")
	if err != nil {
		t.Fatal(err)
	}
	with := func(extra string) string {
		return strings.Replace(sample, "population = {", "population = { "+extra+",", 1)
	}
	for _, extra := range []string{
		`census={profile="retail",sweepID=12,queue={{level=70}},inflight={filter="1-80"}}`,
		`whoDiagnostic={filter="1-80",region="us",observed=42,status="response"}`,
	} {
		got, err := Decode([]byte(with(extra)), "retail")
		if err != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("scanner metadata changed source facts: %v", err)
		}
	}
	if _, err = Decode([]byte(with("unhandled={value=1}")), "retail"); err == nil {
		t.Fatal("unknown population accepted")
	}
}
