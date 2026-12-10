package savedlua

import "testing"

func TestDataOnlyParser(t *testing.T) {
	got, err := Parse([]byte("-- header\nWoWCensusDB={ [\"é\"]={1,true,nil, key=\"a\\n\\195\\169\"} }; Other={}"))
	if err != nil {
		t.Fatal(err)
	}
	row := T(T(got["WoWCensusDB"])["é"])
	if N(row["1"]) != 1 || row["2"] != true || S(row["key"]) != "a\né" {
		t.Fatal(row)
	}
	for _, bad := range []string{"WoWCensusDB=os.execute('bad')", "WoWCensusDB={x=function() end}", "WoWCensusDB={1+2}", "WoWCensusDB={a=1"} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Fatal("accepted executable or truncated input", bad)
		}
	}
}
