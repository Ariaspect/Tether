package driver

import "testing"

func TestNativePolicyDefaults(t *testing.T) {
	standalone := struct{ Driver }{}
	resumer := struct {
		Driver
		InteractiveResumer
	}{}
	if got := NativePolicyFor(standalone, ""); got != (NativePolicy{Mode: NativeStandalone}) {
		t.Errorf("standalone: %+v", got)
	}
	if got := NativePolicyFor(resumer, ""); got != (NativePolicy{Mode: NativeResume}) {
		t.Errorf("resumer: %+v", got)
	}
}
