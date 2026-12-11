package cef

/*
#include <string.h>
#include "browser_client_bridge.h"
#include "permissionhandler_bridge.h"
*/
import "C"
import (
	"fmt"
	"sync"
	"unsafe"
)

// Permissions: a page asks for geolocation, notifications, access to the
// local network, the camera, ... Chromium hands each request to the
// client's cef_permission_handler_t. With the Alloy runtime style - every
// gomium browser - CEF's own default answers nothing (IGNORE): the request
// stays pending, and a subresource waiting for Local Network Access keeps
// the page loading forever. gomium therefore installs the handler on every
// client and refuses what no PermissionHandler decides (PermissionDismiss,
// which Chromium does not remember).

type (
	// PermissionType is a set of permissions of a prompt (bitmask of the
	// Permission* constants).
	PermissionType uint32

	// PermissionResult answers a permission prompt.
	PermissionResult int

	// MediaPermission is a set of media capture permissions (bitmask of the
	// MediaPermission* constants).
	MediaPermission uint32

	// PermissionPrompt describes one permission prompt.
	PermissionPrompt struct {
		// ID identifies the prompt, also in OnDismissPermissionPrompt.
		ID uint64
		// Origin is the origin asking, e.g. "https://example.com".
		Origin string
		// Permissions are the permissions asked for, often one.
		Permissions PermissionType
	}

	// PermissionPromptCallback answers a prompt the handler took over.
	// Continue takes effect once; later calls do nothing. Safe to call
	// from any goroutine.
	PermissionPromptCallback interface {
		Continue(result PermissionResult)
	}

	// MediaAccessCallback answers a media access request the handler took
	// over: Continue with the granted permissions (for getUserMedia all
	// requested ones or none), or Cancel. The first call takes effect.
	MediaAccessCallback interface {
		Continue(allowed MediaPermission)
		Cancel()
	}

	// PermissionHandler decides permission requests of pages. The methods
	// run synchronously on the browser process UI thread: decide quickly,
	// or keep the callback, return true and answer later from another
	// goroutine (e.g. after asking the user).
	PermissionHandler interface {
		// OnShowPermissionPrompt returns true if it answers the prompt via
		// callback (now or later). false refuses it with PermissionDismiss.
		// Chromium stores PermissionAccept and PermissionDeny per origin in
		// the profile and does not ask again for that origin.
		OnShowPermissionPrompt(instance Browser, prompt PermissionPrompt, callback PermissionPromptCallback) bool
		// OnDismissPermissionPrompt reports the end of a prompt the
		// handler took over: the result it gave, or PermissionIgnore when
		// the prompt went away otherwise (navigation, browser closed).
		OnDismissPermissionPrompt(instance Browser, promptID uint64, result PermissionResult)
		// OnRequestMediaAccessPermission returns true if it answers the
		// request via callback (now or later). false denies it.
		OnRequestMediaAccessPermission(instance Browser, origin string, requested MediaPermission, callback MediaAccessCallback) bool
	}

	permissionPromptCallback struct {
		ptr  *C.cef_permission_prompt_callback_t
		once *sync.Once
	}

	mediaAccessCallback struct {
		ptr  *C.cef_media_access_callback_t
		once *sync.Once
	}
)

const (
	PermissionARSession                = PermissionType(C.CEF_PERMISSION_TYPE_AR_SESSION)
	PermissionCameraPanTiltZoom        = PermissionType(C.CEF_PERMISSION_TYPE_CAMERA_PAN_TILT_ZOOM)
	PermissionCameraStream             = PermissionType(C.CEF_PERMISSION_TYPE_CAMERA_STREAM)
	PermissionCapturedSurfaceControl   = PermissionType(C.CEF_PERMISSION_TYPE_CAPTURED_SURFACE_CONTROL)
	PermissionClipboard                = PermissionType(C.CEF_PERMISSION_TYPE_CLIPBOARD)
	PermissionTopLevelStorageAccess    = PermissionType(C.CEF_PERMISSION_TYPE_TOP_LEVEL_STORAGE_ACCESS)
	PermissionDiskQuota                = PermissionType(C.CEF_PERMISSION_TYPE_DISK_QUOTA)
	PermissionLocalFonts               = PermissionType(C.CEF_PERMISSION_TYPE_LOCAL_FONTS)
	PermissionGeolocation              = PermissionType(C.CEF_PERMISSION_TYPE_GEOLOCATION)
	PermissionHandTracking             = PermissionType(C.CEF_PERMISSION_TYPE_HAND_TRACKING)
	PermissionIdentityProvider         = PermissionType(C.CEF_PERMISSION_TYPE_IDENTITY_PROVIDER)
	PermissionIdleDetection            = PermissionType(C.CEF_PERMISSION_TYPE_IDLE_DETECTION)
	PermissionMicStream                = PermissionType(C.CEF_PERMISSION_TYPE_MIC_STREAM)
	PermissionMidiSysex                = PermissionType(C.CEF_PERMISSION_TYPE_MIDI_SYSEX)
	PermissionMultipleDownloads        = PermissionType(C.CEF_PERMISSION_TYPE_MULTIPLE_DOWNLOADS)
	PermissionNotifications            = PermissionType(C.CEF_PERMISSION_TYPE_NOTIFICATIONS)
	PermissionKeyboardLock             = PermissionType(C.CEF_PERMISSION_TYPE_KEYBOARD_LOCK)
	PermissionPointerLock              = PermissionType(C.CEF_PERMISSION_TYPE_POINTER_LOCK)
	PermissionProtectedMediaIdentifier = PermissionType(C.CEF_PERMISSION_TYPE_PROTECTED_MEDIA_IDENTIFIER)
	PermissionRegisterProtocolHandler  = PermissionType(C.CEF_PERMISSION_TYPE_REGISTER_PROTOCOL_HANDLER)
	PermissionStorageAccess            = PermissionType(C.CEF_PERMISSION_TYPE_STORAGE_ACCESS)
	PermissionVRSession                = PermissionType(C.CEF_PERMISSION_TYPE_VR_SESSION)
	PermissionWebAppInstallation       = PermissionType(C.CEF_PERMISSION_TYPE_WEB_APP_INSTALLATION)
	PermissionWindowManagement         = PermissionType(C.CEF_PERMISSION_TYPE_WINDOW_MANAGEMENT)
	PermissionFileSystemAccess         = PermissionType(C.CEF_PERMISSION_TYPE_FILE_SYSTEM_ACCESS)
	// PermissionLocalNetwork: a public origin reaches a private network
	// address (Chromium's Local Network Access).
	PermissionLocalNetwork = PermissionType(C.CEF_PERMISSION_TYPE_LOCAL_NETWORK)
	// PermissionLoopbackNetwork: a public or private origin reaches
	// localhost.
	PermissionLoopbackNetwork = PermissionType(C.CEF_PERMISSION_TYPE_LOOPBACK_NETWORK)
	// PermissionLocalNetworkAccess is the combined permission older
	// Chromium versions asked for instead of the two above; CEF keeps the
	// bit as deprecated.
	PermissionLocalNetworkAccess = PermissionType(C.CEF_PERMISSION_TYPE_LOCAL_NETWORK_ACCESS_DEPRECATED)
	PermissionSensors            = PermissionType(C.CEF_PERMISSION_TYPE_SENSORS)
	PermissionAmbientLogin       = PermissionType(C.CEF_PERMISSION_TYPE_AMBIENT_LOGIN)

	// PermissionAnyLocalNetwork covers every form of local network access.
	PermissionAnyLocalNetwork = PermissionLocalNetworkAccess | PermissionLocalNetwork | PermissionLoopbackNetwork
)

const (
	PermissionAccept  = PermissionResult(C.CEF_PERMISSION_RESULT_ACCEPT)
	PermissionDeny    = PermissionResult(C.CEF_PERMISSION_RESULT_DENY)
	PermissionDismiss = PermissionResult(C.CEF_PERMISSION_RESULT_DISMISS)
	// PermissionIgnore leaves the request unanswered; the page keeps
	// waiting. Rarely what an embedder wants.
	PermissionIgnore = PermissionResult(C.CEF_PERMISSION_RESULT_IGNORE)
)

const (
	MediaPermissionNone                = MediaPermission(C.CEF_MEDIA_PERMISSION_NONE)
	MediaPermissionDeviceAudioCapture  = MediaPermission(C.CEF_MEDIA_PERMISSION_DEVICE_AUDIO_CAPTURE)
	MediaPermissionDeviceVideoCapture  = MediaPermission(C.CEF_MEDIA_PERMISSION_DEVICE_VIDEO_CAPTURE)
	MediaPermissionDesktopAudioCapture = MediaPermission(C.CEF_MEDIA_PERMISSION_DESKTOP_AUDIO_CAPTURE)
	MediaPermissionDesktopVideoCapture = MediaPermission(C.CEF_MEDIA_PERMISSION_DESKTOP_VIDEO_CAPTURE)
)

func (c permissionPromptCallback) Continue(result PermissionResult) {
	c.once.Do(func() {
		defer releaseBase(unsafe.Pointer(c.ptr))
		C.cPermissionPromptCallbackContinue(c.ptr, C.cef_permission_request_result_t(result))
	})
}

// discard drops the reference of a callback the handler did not take over.
func (c permissionPromptCallback) discard() {
	c.once.Do(func() { releaseBase(unsafe.Pointer(c.ptr)) })
}

func (c mediaAccessCallback) Continue(allowed MediaPermission) {
	c.once.Do(func() {
		defer releaseBase(unsafe.Pointer(c.ptr))
		C.cMediaAccessCallbackContinue(c.ptr, C.uint32_t(allowed))
	})
}

func (c mediaAccessCallback) Cancel() {
	c.once.Do(func() {
		defer releaseBase(unsafe.Pointer(c.ptr))
		C.cMediaAccessCallbackCancel(c.ptr)
	})
}

func (c mediaAccessCallback) discard() {
	c.once.Do(func() { releaseBase(unsafe.Pointer(c.ptr)) })
}

// WithPermissionHandler decides the permission requests of the client's
// pages. Without one, every prompt is refused with PermissionDismiss (see
// WithPermissionPolicy for the common "allow these, refuse the rest").
func WithPermissionHandler(handler PermissionHandler) ClientOption {
	return func(c *client) {
		c.permissionHandler = handler
	}
}

// permissionPolicy accepts prompts asking only for allowed permissions and
// dismisses the rest (not stored, so a later policy can still allow them);
// media access follows the same rule through its MediaPermission set.
type permissionPolicy struct {
	allow      PermissionType
	allowMedia MediaPermission
}

func (p permissionPolicy) OnShowPermissionPrompt(_ Browser, prompt PermissionPrompt, callback PermissionPromptCallback) bool {
	if prompt.Permissions != 0 && prompt.Permissions&^p.allow == 0 {
		callback.Continue(PermissionAccept)
	} else {
		callback.Continue(permissionDefaultResult)
	}
	return true
}

func (permissionPolicy) OnDismissPermissionPrompt(Browser, uint64, PermissionResult) {}

func (p permissionPolicy) OnRequestMediaAccessPermission(_ Browser, _ string, requested MediaPermission, callback MediaAccessCallback) bool {
	if requested != 0 && requested&^p.allowMedia == 0 {
		callback.Continue(requested)
	} else {
		callback.Cancel()
	}
	return true
}

// WithPermissionPolicy accepts every prompt that asks only for permissions
// in allow, and media access that asks only for media in allowMedia; all
// other requests are refused (prompts with PermissionDismiss). WithPermissionPolicy(PermissionAnyLocalNetwork,
// 0) lets public pages load resources from localhost and the local network.
func WithPermissionPolicy(allow PermissionType, allowMedia MediaPermission) ClientOption {
	return WithPermissionHandler(permissionPolicy{allow: allow, allowMedia: allowMedia})
}

func permissionHandler(handler *C.cef_permission_handler_t, cefBrowser *C.cef_browser_t) (PermissionHandler, Browser) {
	app := getInstance()
	if app == nil {
		return nil, nil
	}

	app.clientMutex.Lock()
	var found *client
	for _, c := range app.clients {
		c.Lock()
		match := c.permissionHandlerPtr == handler
		c.Unlock()
		if match {
			found = c
			break
		}
	}
	app.clientMutex.Unlock()

	if found == nil {
		return nil, nil
	}
	return found.permissionHandler, found.browserByIdentifier(int(C.cBridgeGetBrowserIdentifier(cefBrowser)))
}

//export goGetPermissionHandler
func goGetPermissionHandler(ptr *C.cef_client_t) *C.cef_permission_handler_t {
	c := getClient(ptr)
	if c == nil {
		return nil
	}

	c.Lock()
	defer c.Unlock()

	// installed without a PermissionHandler too: the default is to refuse,
	// not CEF's IGNORE
	if c.permissionHandlerPtr == nil {
		return nil
	}
	addRefBase(unsafe.Pointer(c.permissionHandlerPtr))
	return c.permissionHandlerPtr
}

// permissionDefaultResult answers prompts no PermissionHandler decides.
// DISMISS refuses this request like DENY, but Chromium does not store it:
// a DENY would block the origin in the profile for good (also for a
// PermissionHandler installed later, and in the in-memory contexts of
// NewRequestContext, which inherit blocks of the global profile).
const permissionDefaultResult = PermissionDismiss

//export goPermissionHandlerOnShowPrompt
func goPermissionHandlerOnShowPrompt(self *C.cef_permission_handler_t,
	cefBrowser *C.cef_browser_t,
	promptID C.uint64_t,
	requestingOrigin *C.cef_string_t,
	requestedPermissions C.uint32_t,
	callback *C.cef_permission_prompt_callback_t) C.int {
	defer releaseBase(unsafe.Pointer(cefBrowser))

	wrapped := permissionPromptCallback{ptr: callback, once: &sync.Once{}}
	prompt := PermissionPrompt{
		ID:          uint64(promptID),
		Origin:      cefToGoString(requestingOrigin),
		Permissions: PermissionType(requestedPermissions),
	}
	handler, browserInstance := permissionHandler(self, cefBrowser)
	if handler == nil {
		if app := getInstance(); app != nil {
			app.options.logger.Debug("permission prompt dismissed, no PermissionHandler",
				"origin", prompt.Origin, "permissions", fmt.Sprintf("%#x", uint32(prompt.Permissions)))
		}
		wrapped.Continue(permissionDefaultResult)
		return 1
	}

	if handler.OnShowPermissionPrompt(browserInstance, prompt, wrapped) {
		// the callback keeps its reference until Continue runs
		return 1
	}
	wrapped.Continue(permissionDefaultResult)
	return 1
}

//export goPermissionHandlerOnDismissPrompt
func goPermissionHandlerOnDismissPrompt(self *C.cef_permission_handler_t,
	cefBrowser *C.cef_browser_t,
	promptID C.uint64_t,
	result C.cef_permission_request_result_t) {
	defer releaseBase(unsafe.Pointer(cefBrowser))

	if handler, browserInstance := permissionHandler(self, cefBrowser); handler != nil {
		handler.OnDismissPermissionPrompt(browserInstance, uint64(promptID), PermissionResult(result))
	}
}

//export goPermissionHandlerOnRequestMediaAccess
func goPermissionHandlerOnRequestMediaAccess(self *C.cef_permission_handler_t,
	cefBrowser *C.cef_browser_t,
	frame *C.cef_frame_t,
	requestingOrigin *C.cef_string_t,
	requestedPermissions C.uint32_t,
	callback *C.cef_media_access_callback_t) C.int {
	defer releaseBase(unsafe.Pointer(cefBrowser))
	defer releaseBase(unsafe.Pointer(frame))

	wrapped := mediaAccessCallback{ptr: callback, once: &sync.Once{}}
	handler, browserInstance := permissionHandler(self, cefBrowser)
	if handler == nil {
		// Alloy's default handling denies media access
		wrapped.discard()
		return 0
	}
	if handler.OnRequestMediaAccessPermission(browserInstance, cefToGoString(requestingOrigin), MediaPermission(requestedPermissions), wrapped) {
		return 1
	}
	wrapped.discard()
	return 0
}
