package fxconfig

import (
	"reflect"
	"strings"
	"testing"
)

func TestSetAcceptsPlainPreferences(t *testing.T) {
	got, err := SetArgs(" fast_mode ", "true")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"config", "set", "fast_mode", "true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("args=%v", got)
	}
	got, err = SetArgs("auto_compact_percent", "40")
	if err != nil || !reflect.DeepEqual(got, []string{"config", "set", "auto_compact_percent", "40"}) {
		t.Fatalf("args=%v err=%v", got, err)
	}
	if _, err := UnsetArgs("status_line.context"); err != nil {
		t.Fatal(err)
	}
}

func TestSetRejectsReservedDeprecatedAndOutOfRange(t *testing.T) {
	for _, key := range []string{"permission", "permission.edit", "provider", "models.gateway", "model", "skill_match_fuzzy", "statusLine"} {
		if _, err := SetArgs(key, "true"); err == nil {
			t.Fatalf("accepted %s", key)
		}
	}
	for _, value := range []string{"9", "81", "no"} {
		if _, err := SetArgs("auto_compact_percent", value); err == nil {
			t.Fatalf("accepted auto_compact_percent=%s", value)
		}
	}
	if _, err := SetArgs("fast_mode", "yes"); err == nil {
		t.Fatal("accepted a non-boolean")
	}
}

func TestSetUnboundedMaxIntErrorAndLeadingDashString(t *testing.T) {
	_, err := SetArgs("max_tool_result_bytes", "512")
	if err == nil {
		t.Fatal("accepted max_tool_result_bytes below minimum")
	}
	if strings.Contains(err.Error(), "to 0") || !strings.Contains(err.Error(), "at least 1024") {
		t.Fatalf("unexpected unbounded-max error wording: %v", err)
	}
	if _, err := SetArgs("theme", "--dark"); err == nil {
		t.Fatal("accepted leading-dash string value")
	}
	if _, err := SetArgs("effort", "-high"); err == nil {
		t.Fatal("accepted leading-dash effort value")
	}
}

func TestStartupScrollbackFollowsTheRelease(t *testing.T) {
	args, err := SetArgsFor(ReleaseBefore0019, nil, "startup_scrollback", "true")
	if err != nil || !reflect.DeepEqual(args, []string{"config", "set", "startup_scrollback", "true"}) {
		t.Fatalf("0.0.18 args=%v err=%v", args, err)
	}
	if _, err := UnsetArgsFor(ReleaseBefore0019, nil, "startup_scrollback"); err != nil {
		t.Fatal(err)
	}
	_, err = SetArgsFor(ReleaseAtLeast0019, nil, "startup_scrollback", "false")
	if err == nil || !strings.Contains(err.Error(), "deprecated") || !strings.Contains(err.Error(), "left unchanged") {
		t.Fatalf("0.0.19 set error = %v", err)
	}
	_, err = UnsetArgsFor(ReleaseAtLeast0019, nil, "startup_scrollback")
	if err == nil || !strings.Contains(err.Error(), "left unchanged") {
		t.Fatalf("0.0.19 unset error = %v", err)
	}
	if _, err := SetArgsFor(ReleaseUnknown, nil, "startup_scrollback", "true"); err != nil {
		t.Fatal(err)
	}
}

func TestExperimentalKeysAreVersionGated(t *testing.T) {
	if _, err := SetArgsFor(ReleaseBefore0019, nil, "experimental.monitor", "true"); err == nil || !strings.Contains(err.Error(), "0.0.19") {
		t.Fatalf("old fx accepted monitor: %v", err)
	}
	args, err := SetArgsFor(ReleaseAtLeast0019, nil, "experimental.sandbox_execution", "false")
	if err != nil || !reflect.DeepEqual(args, []string{"config", "set", "experimental.sandbox_execution", "false"}) {
		t.Fatalf("args=%v err=%v", args, err)
	}
	if _, err := SetArgsFor(ReleaseUnknown, nil, "experimental.monitor", "true"); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaDeprecatedMarkerRefusesTheWrite(t *testing.T) {
	schema := []byte(`{"properties":{"startup_scrollback":{"type":"boolean","deprecated":true},"fast_mode":{"type":"boolean","description":"not a deprecated flag"}}}`)
	keys, err := DeprecatedKeys(schema)
	if err != nil || !reflect.DeepEqual(keys, []string{"startup_scrollback"}) {
		t.Fatalf("keys=%v err=%v", keys, err)
	}
	_, err = SetArgsFor(ReleaseBefore0019, keys, "startup_scrollback", "true")
	if err == nil || !strings.Contains(err.Error(), "schema marks startup_scrollback deprecated") {
		t.Fatalf("error = %v", err)
	}
	if _, err := SetArgsFor(ReleaseBefore0019, keys, "fast_mode", "true"); err != nil {
		t.Fatal(err)
	}
	array := []byte(`[{"name":"theme","x-deprecated":"deprecated"}]`)
	keys, err = DeprecatedKeys(array)
	if err != nil || !reflect.DeepEqual(keys, []string{"theme"}) {
		t.Fatalf("array keys=%v err=%v", keys, err)
	}
	if _, err := DeprecatedKeys([]byte("{")); err == nil {
		t.Fatal("accepted a broken schema")
	}
}
