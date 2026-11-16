package identity

import (
	"net/url"
	"strings"
)

func ProfileContinuation(target string) string {
	if purchaseReturnPath(target) {
		return "/account/complete-profile?return_to=" + url.QueryEscape(target)
	}
	if strings.HasPrefix(target, "/account/complete-profile?") && allowedReturnPath(target) {
		return target
	}
	return "/account/complete-profile"
}
