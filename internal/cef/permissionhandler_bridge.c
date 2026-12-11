#include "permissionhandler_bridge.h"
#include "_cgo_export.h"

static int CEF_CALLBACK on_request_media_access_permission_trampoline(
        struct _cef_permission_handler_t* self,
        struct _cef_browser_t* browser,
        struct _cef_frame_t* frame,
        const cef_string_t* requesting_origin,
        uint32_t requested_permissions,
        struct _cef_media_access_callback_t* callback) {
    return goPermissionHandlerOnRequestMediaAccess(self, browser, frame,
                                                   (cef_string_t*)requesting_origin,
                                                   requested_permissions, callback);
}

static int CEF_CALLBACK on_show_permission_prompt_trampoline(
        struct _cef_permission_handler_t* self,
        struct _cef_browser_t* browser,
        uint64_t prompt_id,
        const cef_string_t* requesting_origin,
        uint32_t requested_permissions,
        struct _cef_permission_prompt_callback_t* callback) {
    return goPermissionHandlerOnShowPrompt(self, browser, prompt_id,
                                           (cef_string_t*)requesting_origin,
                                           requested_permissions, callback);
}

static void CEF_CALLBACK on_dismiss_permission_prompt_trampoline(
        struct _cef_permission_handler_t* self,
        struct _cef_browser_t* browser,
        uint64_t prompt_id,
        cef_permission_request_result_t result) {
    goPermissionHandlerOnDismissPrompt(self, browser, prompt_id, result);
}

struct _cef_permission_handler_t* cPermissionHandlerCreate() { DEBUG_CALL;
    cef_permission_handler_t* handler = (cef_permission_handler_t*)calloc(1, sizeof(cef_permission_handler_t));
    handler -> base.size = sizeof(cef_permission_handler_t);
    initialize_cef_base_ref_counted((cef_base_ref_counted_t*)handler);

    handler -> on_request_media_access_permission = on_request_media_access_permission_trampoline;
    handler -> on_show_permission_prompt = on_show_permission_prompt_trampoline;
    handler -> on_dismiss_permission_prompt = on_dismiss_permission_prompt_trampoline;

    return handler;
}

void cPermissionHandlerFree(struct _cef_permission_handler_t* handler) { DEBUG_CALL;
    ((cef_base_ref_counted_t*)handler)->release((cef_base_ref_counted_t*)handler);
}

void cPermissionPromptCallbackContinue(struct _cef_permission_prompt_callback_t* callback,
                                       cef_permission_request_result_t result) {
    callback->cont(callback, result);
}

void cMediaAccessCallbackContinue(struct _cef_media_access_callback_t* callback,
                                  uint32_t allowed_permissions) {
    callback->cont(callback, allowed_permissions);
}

void cMediaAccessCallbackCancel(struct _cef_media_access_callback_t* callback) {
    callback->cancel(callback);
}
