package admin

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// Each live variant gets its own form posting to its own route, the linked
// coffee is selected, an unlinked variant shows "Itself", and an archived
// variant is left out.
func TestRoastedAsPanel(t *testing.T) {
	productID := uuid.New()
	chopTop := WhiteLabelBaseOption{ID: uuid.New(), Title: "Chop Top"}
	cascadia := WhiteLabelBaseOption{ID: uuid.New(), Title: "Cascadia"}
	linked := domain.Variant{ID: uuid.New(), SKU: "RB-CT-WB"}
	unlinked := domain.Variant{ID: uuid.New(), SKU: "RB-ZZ-WB"}
	archivedAt := linked.CreatedAt
	archived := domain.Variant{ID: uuid.New(), SKU: "RB-OLD-WB", ArchivedAt: &archivedAt}

	var buf bytes.Buffer
	require.NoError(t, RoastedAsPanel(productID,
		[]VariantWithOptions{{Variant: linked}, {Variant: unlinked}, {Variant: archived}},
		map[uuid.UUID]uuid.UUID{linked.ID: chopTop.ID},
		[]WhiteLabelBaseOption{cascadia, chopTop},
	).Render(context.Background(), &buf))
	html := buf.String()

	assert.Contains(t, html, fmt.Sprintf(`action="/admin/catalog/%s/variants/%s/roasted-as"`, productID, linked.ID))
	assert.Contains(t, html, fmt.Sprintf(`action="/admin/catalog/%s/variants/%s/roasted-as"`, productID, unlinked.ID))
	assert.NotContains(t, html, "RB-OLD-WB")
	assert.Contains(t, html, `name="roasted_as_product_id"`)
	assert.Contains(t, html, fmt.Sprintf(`<option value="%s" selected>Chop Top</option>`, chopTop.ID))
	assert.Contains(t, html, `<option value="" selected>Itself</option>`, "the unlinked variant")
	assert.Contains(t, html, "<details class=\"border-t border-rr-border pt-6\" open>", "open when a link is set")
}
