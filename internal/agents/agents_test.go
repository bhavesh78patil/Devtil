package agents

import (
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
	mine, _ := Recall(b, "reviewer", "", 0, true)
	if len(mine) != 1 || !strings.Contains(mine[0].Body, "always") {
		t.Fatalf("recall = %+v", mine)
	}
	if found, _ := Recall(b, "reviewer", "not mine", 0, false); len(found) != 0 {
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
	if left, _ := Recall(b, "reviewer", "", 0, false); len(left) != 0 {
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
	if mems, _ := Recall(b, "temp", "", 0, false); len(mems) != 1 {
		t.Fatal("keepMemory dropped the memory")
	}
	// the definition is already gone; removing the folder still succeeds
	if err := Delete(b, "temp", false); err != nil {
		t.Fatal(err)
	}
	if mems, _ := Recall(b, "temp", "", 0, false); len(mems) != 0 {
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
	brief := Brief(b, a, 5)
	for _, want := range []string{"Reviewer", "Be terse.", "memory_search", "Uses Go 1.25", "okf_search"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief is missing %q:\n%s", want, brief)
		}
	}
}
