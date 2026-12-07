package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/admin"
)

const apiTokensPath = "/admin/settings/api-tokens"

// errNoExpiry is a create form whose lifetime is not one the page offers.
var errNoExpiry = errors.New("choose how long the token lasts")

// handleAdminAPITokens lists the tokens the admin may manage (their own and
// every agent account's) with a form per account that makes one.
func (d *Deps) handleAdminAPITokens(w http.ResponseWriter, r *http.Request) {
	d.renderAPITokens(w, r, settingsFlash(r), "", "")
}

// handleAdminAPITokenCreate makes a token and answers with the page, the
// token on it once. Not a redirect: that would have to carry the token in its
// URL. A refused form redirects back with the reason.
func (d *Deps) handleAdminAPITokenCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ownerID, err := uuid.Parse(r.PostFormValue("owner_id"))
	if err != nil {
		redirectFlashError(w, r, apiTokensPath, "Choose whose token this is.")
		return
	}
	days, err := strconv.Atoi(r.PostFormValue("expires_days"))
	if err != nil || !slices.Contains(admin.APITokenLifetimeDays, days) {
		redirectFlashError(w, r, apiTokensPath, errNoExpiry.Error())
		return
	}

	var (
		raw   string
		owner *domain.Staff
	)
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		owner, txErr = d.StaffService.Get(ctx, tx, ownerID)
		if txErr != nil {
			return txErr
		}
		_, raw, txErr = d.APITokenService.Create(ctx, tx, owner, r.PostFormValue("name"), r.PostForm["scope"],
			time.Now().Add(time.Duration(days)*24*time.Hour), staffActor(r))
		return txErr
	})
	if isAPITokenFormError(err) {
		redirectFlashError(w, r, apiTokensPath, err.Error())
		return
	}
	if err != nil {
		Error(w, r, err)
		return
	}
	// requireStaffSession has already said so; said again here because this
	// is the one admin answer that holds a credential.
	denyCaching(w)
	d.renderAPITokens(w, r, admin.Flash{}, raw, owner.Name)
}

// isAPITokenFormError reports whether err is the form being wrong, which the
// page answers with its message.
func isAPITokenFormError(err error) bool {
	for _, target := range []error{
		app.ErrAPITokenNameRequired, app.ErrAPITokenNameTooLong,
		app.ErrAPITokenScopesRequired, app.ErrAPITokenScopeNotHeld, app.ErrAPITokenExpiry,
		app.ErrAPITokenNotOwner, app.ErrStaffInactive,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// handleAdminAPITokenRevoke revokes a token the admin may manage. Anyone
// else's is not found, through APITokenService.Revoke.
func (d *Deps) handleAdminAPITokenRevoke(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		Error(w, r, app.ErrAPITokenNotFound)
		return
	}
	ctx := r.Context()
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.APITokenService.Revoke(ctx, tx, id, staffActor(r))
	}); err != nil {
		Error(w, r, err)
		return
	}
	redirectFlash(w, r, apiTokensPath, "Token revoked")
}

// renderAPITokens draws the page; newToken is the token just made, or "",
// and newTokenOwner whose it is.
func (d *Deps) renderAPITokens(w http.ResponseWriter, r *http.Request, flash admin.Flash, newToken, newTokenOwner string) {
	ctx := r.Context()
	me, ok := auth.StaffFromContext(ctx)
	if !ok {
		Error(w, r, app.ErrPermissionDenied)
		return
	}
	section, err := d.loadSettingsSection(ctx)
	if err != nil {
		Error(w, r, err)
		return
	}

	owners := []admin.APITokenOwner{{ID: me.ID, Name: me.Name, Role: me.Role, IsSelf: true, Scopes: auth.PermissionsFor(me.Role)}}
	names := map[uuid.UUID]string{me.ID: me.Name}
	ids := []uuid.UUID{me.ID}
	var tokens []domain.APIToken
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		staff, txErr := d.StaffService.List(ctx, tx, 500, 0)
		if txErr != nil {
			return txErr
		}
		for _, s := range staff {
			if !s.Role.IsAgent() {
				continue
			}
			names[s.ID] = s.Name
			ids = append(ids, s.ID)
			if s.IsActive {
				owners = append(owners, admin.APITokenOwner{ID: s.ID, Name: s.Name, Role: s.Role, Scopes: auth.PermissionsFor(s.Role)})
			}
		}
		tokens, txErr = d.APITokenService.ListForStaff(ctx, tx, ids)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}
	rows := make([]admin.APITokenRow, 0, len(tokens))
	for _, t := range tokens {
		rows = append(rows, admin.APITokenRow{Token: t, OwnerName: names[t.StaffID]})
	}

	name, role := staffNameRole(r)
	props := admin.APITokensProps{
		Nav:           section.nav(role),
		Owners:        owners,
		Tokens:        rows,
		NewToken:      newToken,
		NewTokenOwner: newTokenOwner,
		Flash:         flash,
		Now:           time.Now(),
		MerchantTZ:    d.MerchantTZ,
		StaffName:     name,
		StaffRole:     role,
	}
	w.Header().Set("Vary", "HX-Request")
	if IsHTMX(r) {
		admin.APITokensContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	admin.APITokens(props).Render(ctx, w) //nolint:errcheck
}
