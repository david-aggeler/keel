package exec

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

var goProfileExclusions = map[string]string{
	"AR": "runs other code", "CC": "runs other code", "CXX": "runs other code", "GCCGO": "runs other code", "PKG_CONFIG": "runs other code",
	"CGO_CFLAGS": "compiler flags", "CGO_CPPFLAGS": "compiler flags", "CGO_CXXFLAGS": "compiler flags", "CGO_FFLAGS": "compiler flags", "CGO_LDFLAGS": "compiler flags", "GOFLAGS": "runs other code", "GOCACHEPROG": "runs other code", "GOPACKAGESDRIVER": "runs other code", "GOAUTH": "carries access",
	"GOEXE": "computed", "GOGCCFLAGS": "computed", "GOHOSTARCH": "computed", "GOHOSTOS": "computed", "GOMOD": "computed", "GOTELEMETRYDIR": "computed", "GOTOOLDIR": "computed", "GOVERSION": "computed", "GOTELEMETRY": "telemetry preference outside the profile",
}

func checkGoProfile(keys map[string]any) error {
	for key := range keys {
		in := false
		for _, name := range profileVariables(ProfileGo) {
			in = in || key == name
		}
		reason, excluded := goProfileExclusions[key]
		if in == excluded || excluded && reason == "" {
			return fmt.Errorf("unclassified or duplicate Go variable %s", key)
		}
	}
	return nil
}

// DHF-TEST: keel/requirement-211, keel/ac-994
func TestGoProfileDrift(t *testing.T) {
	out := NewCapture(65536)
	p, err := ProcessStart(context.Background(), Request{Program: "go", Args: []string{"env", "-json"}, Stdout: out})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Wait(); err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err = json.Unmarshal(out.Bytes(), &keys); err != nil {
		t.Fatal(err)
	}
	if err = checkGoProfile(keys); err != nil {
		t.Fatal(err)
	}
	keys["GONEWKEY"] = ""
	if err = checkGoProfile(keys); err == nil || !strings.Contains(err.Error(), "GONEWKEY") {
		t.Fatal("new toolchain key was missed")
	}
	for _, name := range []string{"GOMAXPROCS", "GOMEMLIMIT", "GOGC", "GOTRACEBACK"} {
		if !strings.Contains(" "+profileNames[ProfileGo]+" ", " "+name+" ") {
			t.Fatalf("missing runtime variable %s", name)
		}
	}
}
