package main

import (
	"errors"
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/passwordchange"
)

func newPasswordChangeReceiver(cfg config.Config, repository *db.IdentityStore) (http.Handler, error) {
	if !cfg.PasswordChange.Enabled {
		return nil, nil
	}
	if !cfg.Identity.Enabled || repository == nil {
		return nil, errors.New("password-change receiver requires configured durable identity")
	}
	return passwordchange.NewReceiver(passwordchange.ReceiverOptions{
		Tenant: cfg.PasswordChange.Tenant, Issuer: cfg.Identity.Issuer,
		ConnectionID: cfg.PasswordChange.ConnectionID, Deployment: cfg.PasswordChange.Deployment,
		Keys: cfg.PasswordChange.Keys, Sink: repository,
	})
}
