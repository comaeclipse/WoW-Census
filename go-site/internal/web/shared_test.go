package web

import (
	"os"
	"testing"
)

func TestWriteShared(t *testing.T) {
	dir := os.Getenv("WC_SHARED_OUT")
	if dir == "" {
		t.Skip()
	}
	os.WriteFile(dir+"/sitemap.xml", []byte(sitemapXML()), 0o644)
	os.WriteFile(dir+"/llms.txt", []byte(llmsTXT()), 0o644)
	os.WriteFile(dir+"/robots.txt", []byte(robotsTXT()), 0o644)
	os.WriteFile(dir+"/ai.json", []byte(aiCatalogJSON()), 0o644)
}
