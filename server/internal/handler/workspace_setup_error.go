package handler

import (
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"net/http"
)

func writeSetupQuarantineError(w http.ResponseWriter, err error) bool {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "55000" || pe.ConstraintName != "workspace_setup_not_ready" {
		return false
	}
	writeErrorCode(w, http.StatusConflict, "workspace_setup_not_ready", "workspace setup is not ready")
	return true
}
