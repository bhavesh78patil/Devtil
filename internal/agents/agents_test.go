package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bhavesh78patil/devtil/internal/okf"
)

func bundle(t *testing.T) *okf.Bundle {
	t.Helper()
	b, err := okf.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSaveRoundTripsAndGetsAUniqueSlug(t *testing.T) {
	b := bundle(t)
	a, err := Save(b, Agent{
		Name: "Kafka Investigator", Description: "Finds out what happened on a topic.",
		Instructions: "Always say which cluster you read.", Glyph: "KI", Color: "apis",
		Groups: []string{"kafka", "text", "kafka"}, Tools: []string{"kafka_consume"},
		Connections: []string{"kafka/dev"}, Memory: true, Knowledge: KnowledgeWrite,
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if a.Slug != "kafka-investigator" {
		t.Fatalf("slug = %q", a.Slug)
	}
	if strings.Join(a.Groups, ",") != "kafka,text" || a.Knowledge != KnowledgeWrite || a.Glyph != "KI" ||
		a.Instructions != "Always say which cluster you read." || !a.Memory || a.Connections[0] != "kafka/dev" {
		t.Fatalf("round trip lost something: %+v", a)
	}
	second, err := Save(b, Agent{Name: "Kafka investigator"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if second.Slug != "kafka-investigator-2" {
		t.Fatalf("second slug = %q, want a unique one", second.Slug)
	}
	list, _ := List(b)
	if len(list) != 2 {
		t.Fatalf("listed %d agents", len(list))
	}
	// saving with the slug updates in place
	a.Description = "changed"
	if _, err := Save(b, *a, "test"); err != nil {
		t.Fatal(err)
	}
	if got, _ := Get(b, a.Slug); got.Description != "changed" {
		t.Fatalf("update did not stick: %+v", got)
	}
	if list, _ := List(b); len(list) != 2 {
		t.Fatalf("an update created a new agent: %d", len(list))
	}
}

func TestMemoryIsScopedLinkedAndRecalled(t *testing.T) {
	b := bundle(t)
	a, _ := Save(b, Agent{Name: "Reviewer", Memory: true}, "test")
	other, _ := Save(b, Agent{Name: "Other", Memory: true}, "test")

	doc, err := Remember(b, a, RememberOptions{Title: "Prefers table-driven tests", Body: "Use t.Run per case."}, "agent:reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Path != "/agents/reviewer/memory/prefers-table-driven-tests.md" {
		t.Fatalf("path = %s", doc.Path)
	}
	if doc.Type() != TypeMemory || !strings.Contains(doc.Body, "](/agents/reviewer/agent.md)") {
		t.Fatalf("memory is not typed and linked back: %+v", doc)
	}
	// same title updates rather than duplicating
	if _, err := Remember(b, a, RememberOptions{Title: "Prefers table-driven tests", Body: "Use t.Run per case, always."}, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := Remember(b, other, RememberOptions{Title: "Something else", Body: "not mine"}, "x"); err != nil {
		t.Fatal(err)
	}
	mine, _ := Recall(b, "reviewer", Query{Body: true})
	if len(mine) != 1 || !strings.Contains(mine[0].Body, "always") {
		t.Fatalf("recall = %+v", mine)
	}
	if found, _ := Recall(b, "reviewer", Query{Text: "not mine"}); len(found) != 0 {
		t.Fatal("recall leaked another agent's memory")
	}
	// escaping the memory folder is refused
	if _, err := Remember(b, a, RememberOptions{Title: "x", Body: "y", Path: "../../other/agent.md"}, "x"); err == nil {
		t.Fatal("wrote outside the memory folder")
	}
	if err := Forget(b, "reviewer", "/agents/other/memory/something-else.md"); err == nil {
		t.Fatal("forgot another agent's memory")
	}
	if err := Forget(b, "reviewer", "prefers-table-driven-tests"); err != nil {
		t.Fatal(err)
	}
	if left, _ := Recall(b, "reviewer", Query{}); len(left) != 0 {
		t.Fatalf("forget left %d", len(left))
	}
	// the graph has no broken links from memories
	if problems, _ := b.Validate(); len(problems) != 0 {
		t.Fatalf("validate: %v", problems)
	}
}

func TestDeleteKeepsOrDropsMemory(t *testing.T) {
	b := bundle(t)
	a, _ := Save(b, Agent{Name: "Temp", Memory: true}, "test")
	Remember(b, a, RememberOptions{Title: "fact", Body: "x"}, "t")
	if err := Delete(b, "temp", true); err != nil {
		t.Fatal(err)
	}
	if mems, _ := Recall(b, "temp", Query{}); len(mems) != 1 {
		t.Fatal("keepMemory dropped the memory")
	}
	// the definition is already gone; removing the folder still succeeds
	if err := Delete(b, "temp", false); err != nil {
		t.Fatal(err)
	}
	if mems, _ := Recall(b, "temp", Query{}); len(mems) != 0 {
		t.Fatal("delete without keepMemory left memory behind")
	}
	if err := Delete(b, "../x", false); err == nil {
		t.Fatal("accepted a bad slug")
	}
}

func TestBriefCarriesInstructionsAndRecentMemory(t *testing.T) {
	b := bundle(t)
	a, _ := Save(b, Agent{Name: "Reviewer", Instructions: "Be terse.", Memory: true, Knowledge: KnowledgeRead}, "t")
	Remember(b, a, RememberOptions{Title: "Uses Go 1.25", Body: "toolchain"}, "t")
	brief := Brief(b, a, 5, "")
	for _, want := range []string{"Reviewer", "Be terse.", "memory_search", "Uses Go 1.25", "okf_search"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief is missing %q:\n%s", want, brief)
		}
	}
}

func TestMemoryPerProject(t *testing.T) {
	b := bundle(t)
	a, _ := Save(b, Agent{Name: "R", Memory: true}, "t")
	put := func(title, body, project string) string {
		d, err := Remember(b, a, RememberOptions{Title: title, Body: body, Project: project}, "t")
		if err != nil {
			t.Fatal(err)
		}
		return d.Path
	}
	shop, bank := put("Run the tests", "make test", "Shop"), put("Run the tests", "gradle test", "Bank")
	put("Style", "The developer likes short tests", "")
	if shop == bank || shop != "/agents/r/memory/shop/run-the-tests.md" {
		t.Fatal(shop, bank)
	}
	if put("Run the tests", "make check", "shop") != shop {
		t.Error("the same title in the same project is the same memory")
	}
	if x, y := put("x", "y", "支付"), put("x", "y", "商店"); x == y {
		t.Error("two projects share a folder", x)
	}
	got, _ := Recall(b, "r", Query{Text: "tests", Project: "Shop", Body: true})
	if len(got) != 3 || !strings.Contains(got[0].Body, "make check") || got[1].Title != "Style" || got[2].Project != "Bank" {
		t.Errorf("%+v", got)
	}
	if brief := Brief(b, a, 15, "shop"); strings.Contains(brief, bank) || !strings.Contains(brief, shop) || !strings.Contains(brief, "Style") {
		t.Error(brief)
	}
	// an edit can move it to every project, in place
	d, err := Remember(b, a, RememberOptions{Title: "Run the tests", Body: "make", Path: shop}, "t")
	if err != nil || d.Path != shop || d.Frontmatter["project"] != nil {
		t.Error(d, err)
	}
	if all, _ := RecallAll(b, Query{Limit: 2}); len(all) != 2 {
		t.Error(all)
	}
}

func TestSecretsAreMaskedBeforeSaving(t *testing.T) {
	b := bundle(t)
	a, _ := Save(b, Agent{Name: "R", Memory: true}, "t")
	key := "ghp_" + strings.Repeat("a1B2", 9)
	d1, _ := Remember(b, a, RememberOptions{Title: "Key", Body: "Use " + key, Description: key}, "t")
	d2, _ := ShareNote(b, "Key", "Use "+key, "", "t")
	for _, d := range []*okf.Doc{d1, d2} {
		raw, err := os.ReadFile(filepath.Join(b.Root(), filepath.FromSlash(d.Path)))
		if err != nil || strings.Contains(string(raw), key) {
			t.Errorf("%s %v", raw, err)
		}
	}
}
