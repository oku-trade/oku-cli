package cli

import "testing"

// Schema examples are copied by agents into --input, so placeholder values
// must fit each field (OKU-10146).
func TestInputSchemaExamplesFitFields(t *testing.T) {
	for path, h := range (&App{}).commandTable() {
		if h.flags == nil {
			continue
		}
		s, err := InputSchema(path)
		if err != nil {
			continue
		}
		ex := s["examples"].([]any)[0].(map[string]any)
		for k, v := range ex {
			if v == "BTC" && k != "market" {
				t.Errorf("%s: %s example is %q", path, k, v)
			}
			if k == "chain" && v != "1" {
				t.Errorf("%s: chain example %v", path, v)
			}
		}
	}
}
