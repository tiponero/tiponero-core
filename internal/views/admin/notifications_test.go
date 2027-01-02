package admin

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/tiponero/tiponero-core/internal/database"
)

var checkedAttr = regexp.MustCompile(`\schecked`)

func renderEventCheckboxes(t *testing.T, selected string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := eventCheckboxes(selected).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render eventCheckboxes: %v", err)
	}
	return buf.String()
}

func TestAllEventsSelected(t *testing.T) {
	if allEventsSelected("") {
		t.Fatal("empty selection reported as all events")
	}
	if allEventsSelected(database.EventPaymentConfirmed) {
		t.Fatal("single event reported as all events")
	}
	if !allEventsSelected(database.JoinEvents(database.AllEvents)) {
		t.Fatal("full selection not reported as all events")
	}
}

func TestEventCheckboxesRendersAllFirst(t *testing.T) {
	html := renderEventCheckboxes(t, "")
	if strings.Count(html, `name="events"`) != len(database.AllEvents) {
		t.Fatalf("event checkboxes = %d, want %d", strings.Count(html, `name="events"`), len(database.AllEvents))
	}
	allIndex := strings.Index(html, `x-model="all"`)
	firstEvent := strings.Index(html, `name="events"`)
	if allIndex < 0 || firstEvent < 0 || allIndex > firstEvent {
		t.Fatalf("all option missing or not first:\n%s", html)
	}
	if !strings.Contains(html, "grid grid-cols-2 md:grid-cols-4 gap-2") {
		t.Fatalf("event grid classes changed:\n%s", html)
	}
	allInput := regexp.MustCompile(`<input[^>]*x-model="all"[^>]*>`).FindString(html)
	if allInput == "" {
		t.Fatalf("all input missing:\n%s", html)
	}
	if checkedAttr.MatchString(allInput) {
		t.Fatalf("all input checked for an empty selection: %s", allInput)
	}
	if strings.Contains(allInput, `name="events"`) {
		t.Fatalf("all input submits an events value: %s", allInput)
	}
}

func TestEventCheckboxesChecksAllWhenEveryEventSelected(t *testing.T) {
	html := renderEventCheckboxes(t, database.JoinEvents(database.AllEvents))
	allInput := regexp.MustCompile(`<input[^>]*x-model="all"[^>]*>`).FindString(html)
	if !checkedAttr.MatchString(allInput) {
		t.Fatalf("all input not checked for a full selection: %s", allInput)
	}

	partial := renderEventCheckboxes(t, database.EventPaymentConfirmed)
	partialAll := regexp.MustCompile(`<input[^>]*x-model="all"[^>]*>`).FindString(partial)
	if checkedAttr.MatchString(partialAll) {
		t.Fatalf("all input checked for a partial selection: %s", partialAll)
	}
	checkedInputs := len(regexp.MustCompile(`<input[^>]*\schecked`).FindAllString(partial, -1))
	if checkedInputs != 1 {
		t.Fatalf("checked inputs = %d, want 1 (the selected event)", checkedInputs)
	}
}
