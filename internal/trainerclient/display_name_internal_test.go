package trainerclient

import "testing"

func Test_normalizeDisplayName_cleans(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"line break and override", "\u202eIvan\n\u200bPetrov\x00", "Ivan Petrov"},
		{"nothing visible falls back", "\u200b\u2066\ufeff", "Client"},
		{"joined emoji stays", "👨\u200d👩\u200d👧", "👨\u200d👩\u200d👧"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeDisplayName(tt.in); got != tt.want {
				t.Errorf("normalizeDisplayName(%+q) = %+q, want %+q", tt.in, got, tt.want)
			}
		})
	}
}
