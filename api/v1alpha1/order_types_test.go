package v1alpha1

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestPhasesMatchEnum keeps Phases in step with the Phase Enum marker.
func TestPhasesMatchEnum(t *testing.T) {
	src, err := os.ReadFile("order_types.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^// \+kubebuilder:validation:Enum=(.*)\ntype Phase string`).FindSubmatch(src)
	if m == nil {
		t.Fatal("no Enum marker on Phase")
	}
	var got []string
	for _, p := range Phases {
		got = append(got, string(p))
	}
	if want := strings.Split(string(m[1]), ";"); !slices.Equal(got, want) {
		t.Errorf("Phases %v, Enum %v", got, want)
	}
}
