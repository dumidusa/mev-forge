package dexquote

import "testing"

func keys(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// Base: all 5 venues in the R1 order; chain #2 with only a Uniswap V3 fork quoter: 1 venue; nothing: an error;
// an Aerodrome router without its factory: an error (never a venue with a zero factory).
func TestVenuesFromConfigKeys(t *testing.T) {
	a := "0x0000000000000000000000000000000000000001"
	base := map[string]string{"univ3_quoter_v2": a, "slipstream_quoter": a, "slipstream_caps_quoter": a, "slipstream_g3_quoter": a,
		"aerodrome_router": a, "aerodrome_pool_factory": a}
	v, err := BaseVenues(keys(base))
	if err != nil || len(v) != 5 || v[0].Name != "univ3" || v[4].Name != "aero-v2" || v[4].Factory.String() != a {
		t.Fatalf("base: %v %+v", err, v)
	}
	v, err = BaseVenues(keys(map[string]string{"univ3_quoter_v2": a}))
	if err != nil || len(v) != 1 || v[0].Kind != V3 {
		t.Fatalf("v3 fork only: %v %+v", err, v)
	}
	if _, err := BaseVenues(keys(map[string]string{})); err == nil {
		t.Fatal("no venue must be an error")
	}
	if _, err := BaseVenues(keys(map[string]string{"aerodrome_router": a})); err == nil {
		t.Fatal("router without factory must be an error")
	}
}
