package redact

import (
	"reflect"
	"testing"
)

// DHF-TEST: keel/requirement-195
func TestStringWithOffsetsMapsExpandedCredentialSyntax(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		offsets     []int
		want        string
		wantOffsets []int
	}{
		{
			name:        "bearer scheme and token68",
			input:       "x bearer abc123 y",
			offsets:     []int{0, 2, 8, 9, 15, 17},
			want:        "x bearer [REDACTED] y",
			wantOffsets: []int{0, 2, -1, -1, 19, 21},
		},
		{
			name:        "case-insensitive password key",
			input:       "x PASSWORD=s1 y",
			offsets:     []int{0, 2, 10, 11, 13, 15},
			want:        "x PASSWORD=*** y",
			wantOffsets: []int{0, 2, -1, -1, 14, 16},
		},
		{
			name:        "empty user URL userinfo",
			input:       "x postgres://:s@h y",
			offsets:     []int{0, 10, 13, 14, 16, 19},
			want:        "x postgres://:***@h y",
			wantOffsets: []int{0, 10, -1, -1, 18, 21},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, gotOffsets := StringWithOffsets(tc.input, tc.offsets)
			if got != tc.want {
				t.Fatalf("StringWithOffsets(%q) string = %q, want %q", tc.input, got, tc.want)
			}
			if !reflect.DeepEqual(gotOffsets, tc.wantOffsets) {
				t.Fatalf("StringWithOffsets(%q) offsets = %v, want %v", tc.input, gotOffsets, tc.wantOffsets)
			}
		})
	}
}

// DHF-TEST: keel/requirement-177
func TestStringWithOffsetsConfinesUserinfoToAuthority(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		offsets     []int
		want        string
		wantOffsets []int
	}{
		{
			name:        "userinfo password is narrowed",
			input:       "x http://u:secret@h/p y",
			offsets:     []int{0, 17, 22, 23},
			want:        "x http://u:***@h/p y",
			wantOffsets: []int{0, -1, 19, 20},
		},
		{
			name:        "later email does not extend URL authority",
			input:       "http://host:8080/x contact admin@example.com",
			offsets:     []int{0, 11, 16, 27, 44},
			want:        "http://host:8080/x contact admin@example.com",
			wantOffsets: []int{0, 11, 16, 27, 44},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, gotOffsets := StringWithOffsets(tc.input, tc.offsets)
			if got != tc.want {
				t.Fatalf("StringWithOffsets(%q) string = %q, want %q", tc.input, got, tc.want)
			}
			if !reflect.DeepEqual(gotOffsets, tc.wantOffsets) {
				t.Fatalf("StringWithOffsets(%q) offsets = %v, want %v", tc.input, gotOffsets, tc.wantOffsets)
			}
		})
	}
}
