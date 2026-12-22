package db

import (
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func decodeCommandCertificateIntent(o certificateOperation) (certificateIntent, error) {
	if len(o.Intent) == 0 || len(o.Intent) > 128<<10 {
		return certificateIntent{}, identity.ErrRecoveryUnavailable
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(o.Intent, &fields) != nil || fields == nil {
		return certificateIntent{}, identity.ErrRecoveryUnavailable
	}
	_, command := fields["command"]
	_, graph := fields["capacity_graph"]
	_, reference := fields["capacity_v2"]
	if !command && !graph && !reference {
		return decodeCommandCertificateLegacyIntent(o.Intent)
	}
	if reference {
		if command || graph {
			return certificateIntent{}, identity.ErrRecoveryUnavailable
		}
		return decodeCertificateCommandIntent(o)
	}
	if !command || !graph {
		return certificateIntent{}, identity.ErrRecoveryUnavailable
	}
	switch o.Kind {
	case "finalize", "revoke", "reissue", "correct_name":
	default:
		return certificateIntent{}, identity.ErrRecoveryUnavailable
	}
	in, err := decodeCertificateCommandIntent(o)
	if err != nil || in.Command == nil || in.CapacityGraph == nil || in.CapacityV2 != nil {
		return certificateIntent{}, identity.ErrRecoveryUnavailable
	}
	return in, nil
}
