package inspects

import (
	"context"
	"testing"
	"wowcensus.io/go-site/internal/ingest/staging"
)

func TestClientRetainsBetaAndLive(t *testing.T) {
	raw := []byte(`NameplateInspectDB={["Player-1-ABC"]={name="Test Hero",class="WARRIOR",level=30,time=1793000000,list={{node=1,rank=1,max=5,name="Talent"}}},["Player-1-ABD"]={name="Test Hero",flavor="forever",class="WARRIOR",level=30,time=1794000000,list={{node=1,rank=1,max=5,name="Talent"}}}}`)
	plans, err := PrepareClient(context.Background(), staging.Submission{Edition: "forever", Region: "us", Payload: raw})
	if err != nil || len(plans) != 2 {
		t.Fatal(len(plans), err)
	}
}
