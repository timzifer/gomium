#ifndef PERMISSION_HANDLER_BRIDGE_H
#define PERMISSION_HANDLER_BRIDGE_H

#include "debug.h"
#include "memory.h"
#include <stdlib.h>
#include "include/capi/cef_client_capi.h"
#include "include/capi/cef_permission_handler_capi.h"

struct _cef_permission_handler_t* cPermissionHandlerCreate();
void cPermissionHandlerFree(struct _cef_permission_handler_t*);

void cPermissionPromptCallbackContinue(struct _cef_permission_prompt_callback_t* callback,
                                       cef_permission_request_result_t result);
void cMediaAccessCallbackContinue(struct _cef_media_access_callback_t* callback,
                                  uint32_t allowed_permissions);
void cMediaAccessCallbackCancel(struct _cef_media_access_callback_t* callback);

#endif
