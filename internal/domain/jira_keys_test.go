package domain

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeJiraKeys(t *testing.T) {
	got, err := NormalizeJiraKeys([]string{" proj-123 ", "PROJ-123", "foo_bar-9"})
	if err != nil || !reflect.DeepEqual(got, []string{"PROJ-123", "FOO_BAR-9"}) {
		t.Fatalf("got %v, err %v", got, err)
	}
	if got, err = NormalizeJiraKeys([]string{}); err != nil || got != nil {
		t.Fatalf("clear: %#v %v", got, err)
	}
	for _, bad := range []string{"https://jira.example/browse/PROJ-123", "PROJ-0", "1PROJ-1", "PROJ-12345678901"} {
		if _, err := NormalizeJiraKeys([]string{bad}); err == nil || !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "not a link") {
			t.Fatalf("bad value %q: %v", bad, err)
		}
	}
	if _, err := NormalizeJiraKeys(make([]string, 51)); err == nil {
		t.Fatal("accepted more than 50 keys")
	}
}
