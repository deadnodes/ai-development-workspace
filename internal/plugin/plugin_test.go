package plugin

import "testing"

func TestOffTextNeeds(t *testing.T) {
	for _, tt := range []struct {
		plugin       Plugin
		installation string
		product      string
	}{
		{Plugin{Title: "Builds"}, `Plugin "Builds" is off. An administrator can switch it on in Settings.`, `Plugin "Builds" is off for this Product. It can be switched on in Settings.`},
		{Plugin{Title: "Delivery", Needs: []string{"builds"}}, `Plugin "Delivery" is off. An administrator can switch it on in Settings. It needs "builds".`, `Plugin "Delivery" is off for this Product. It can be switched on in Settings. It needs "builds".`},
	} {
		if got := OffText(tt.plugin); got != tt.installation {
			t.Errorf("installation text = %q, want %q", got, tt.installation)
		}
		if got := ProductOffText(tt.plugin); got != tt.product {
			t.Errorf("Product text = %q, want %q", got, tt.product)
		}
	}
}
