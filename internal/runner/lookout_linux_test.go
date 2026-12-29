package runner

import "testing"

func TestAddress(t *testing.T) {
	for in, want := range map[string]string{
		"0100007F:1F90":                         "127.0.0.1:8080",
		"0000000000000000FFFF00000100007F:0050": "127.0.0.1:80",
		"B80D0120000000000000000001000000:01BB": "[2001:db8::1]:443",
	} {
		if got, ok := address(in); !ok || got.String() != want {
			t.Errorf("%s = %v, %v; want %s", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "xyz:1", "0100007F", "01:0050"} {
		if got, ok := address(in); ok {
			t.Errorf("%q = %v", in, got)
		}
	}
}
