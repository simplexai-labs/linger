package native

import "testing"

func TestDSHCatalogMarksNestedCurrentModelDefault(t *testing.T) {
	options := []dshConfigOption{{
		ID: "model", Category: "model", CurrentValue: `["deepseek-official","deepseek-v4-flash"]`,
		Options: []dshConfigChoice{{
			Group: "deepseek-official", Name: "DeepSeek",
			Options: []dshConfigChoice{
				{Value: `["deepseek-official","deepseek-v4-flash"]`, Name: "deepseek-v4-flash"},
				{Value: `["deepseek-official","deepseek-v4-pro"]`, Name: "deepseek-v4-pro"},
			},
		}},
	}}
	catalog := dshCatalog(options)
	if len(catalog.Models) != 2 {
		t.Fatalf("catalog = %+v", catalog)
	}
	for _, model := range catalog.Models {
		wantDefault := model.ID == `["deepseek-official","deepseek-v4-flash"]`
		if model.Default != wantDefault {
			t.Fatalf("model %q default = %v, want %v", model.ID, model.Default, wantDefault)
		}
	}
}
