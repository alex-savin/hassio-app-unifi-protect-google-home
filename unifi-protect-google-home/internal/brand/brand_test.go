package brand

import (
	"os"
	"testing"
)

// TestIconMatchesStoreIcon keeps the pages' icon identical to the add-on
// store's: go:embed cannot reach the add-on directory, so this package
// holds a copy of ../../icon.svg.
func TestIconMatchesStoreIcon(t *testing.T) {
	store, err := os.ReadFile("../../icon.svg")
	if err != nil {
		t.Fatal(err)
	}
	if string(store) != IconSVG {
		t.Fatal("internal/brand/icon.svg differs from the add-on's icon.svg: copy icon.svg here after changing the icon (and re-render icon.png)")
	}
}
