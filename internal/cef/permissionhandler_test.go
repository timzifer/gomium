package cef

import "testing"

type recordedPrompt struct{ results []PermissionResult }

func (r *recordedPrompt) Continue(result PermissionResult) { r.results = append(r.results, result) }

type recordedMedia struct {
	allowed   []MediaPermission
	cancelled int
}

func (r *recordedMedia) Continue(allowed MediaPermission) { r.allowed = append(r.allowed, allowed) }
func (r *recordedMedia) Cancel()                          { r.cancelled++ }

func TestPermissionPolicyPrompts(t *testing.T) {
	policy := permissionPolicy{allow: PermissionAnyLocalNetwork | PermissionClipboard}
	cases := []struct {
		asked PermissionType
		want  PermissionResult
	}{
		{PermissionLoopbackNetwork, PermissionAccept},
		{PermissionLocalNetwork | PermissionLoopbackNetwork, PermissionAccept},
		{PermissionLocalNetworkAccess, PermissionAccept},
		{PermissionClipboard, PermissionAccept},
		{PermissionGeolocation, PermissionDismiss},
		// one allowed, one not: the prompt as a whole is refused
		{PermissionLoopbackNetwork | PermissionGeolocation, PermissionDismiss},
		{0, PermissionDismiss},
	}
	for _, c := range cases {
		cb := &recordedPrompt{}
		if !policy.OnShowPermissionPrompt(nil, PermissionPrompt{Permissions: c.asked}, cb) {
			t.Errorf("%#x: policy did not take the prompt", c.asked)
			continue
		}
		if len(cb.results) != 1 || cb.results[0] != c.want {
			t.Errorf("%#x: answered %v, want %v", c.asked, cb.results, c.want)
		}
	}
}

func TestPermissionPolicyMedia(t *testing.T) {
	policy := permissionPolicy{allowMedia: MediaPermissionDeviceAudioCapture | MediaPermissionDeviceVideoCapture}

	cb := &recordedMedia{}
	policy.OnRequestMediaAccessPermission(nil, "https://a", MediaPermissionDeviceVideoCapture, cb)
	if len(cb.allowed) != 1 || cb.allowed[0] != MediaPermissionDeviceVideoCapture || cb.cancelled != 0 {
		t.Errorf("allowed video: %+v", cb)
	}

	cb = &recordedMedia{}
	policy.OnRequestMediaAccessPermission(nil, "https://a", MediaPermissionDeviceVideoCapture|MediaPermissionDesktopVideoCapture, cb)
	if len(cb.allowed) != 0 || cb.cancelled != 1 {
		t.Errorf("desktop capture not allowed: %+v", cb)
	}

	cb = &recordedMedia{}
	permissionPolicy{}.OnRequestMediaAccessPermission(nil, "https://a", MediaPermissionDeviceAudioCapture, cb)
	if cb.cancelled != 1 {
		t.Errorf("empty policy: %+v", cb)
	}
}

func TestPermissionDefaultIsNotRemembered(t *testing.T) {
	// Chromium stores ACCEPT and DENY per origin; the default must be
	// neither, and must not be IGNORE (the request would stay pending)
	switch permissionDefaultResult {
	case PermissionAccept, PermissionDeny, PermissionIgnore:
		t.Fatalf("default result %v", permissionDefaultResult)
	}
}
