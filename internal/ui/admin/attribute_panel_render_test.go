package admin

import (
	"bytes"
	"context"
	"regexp"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// A form inside another form is dropped by the HTML parser on a full page
// load (htmx fragment swaps keep it), and the outer save form then posted
// nothing. Every form in the panel must stand alone, and each "Remove set"
// button must point at a form that exists.
func TestAttributesPanelHasNoNestedForms(t *testing.T) {
	setA := domain.AttributeSet{ID: uuid.New(), Name: "Coffee Profile", Keys: []domain.AttributeKey{
		{ID: uuid.New(), Name: "Roast level", ValueType: domain.AttributeValueTypeText},
	}}
	setB := domain.AttributeSet{ID: uuid.New(), Name: "Packaging", Keys: []domain.AttributeKey{
		{ID: uuid.New(), Name: "Recyclable", ValueType: domain.AttributeValueTypeBoolean},
	}}
	props := AttributesPanelProps{
		Product:      &domain.Product{ID: uuid.New()},
		AssignedSets: []domain.AttributeSet{setA, setB},
		AllSets:      []domain.AttributeSet{setA, setB},
	}
	var buf bytes.Buffer
	require.NoError(t, AttributesPanel(props).Render(context.Background(), &buf))
	html := buf.String()

	depth, forms := 0, 0
	for _, tag := range regexp.MustCompile(`<(/?)form[\s>]`).FindAllStringSubmatch(html, -1) {
		if tag[1] == "/" {
			depth--
			continue
		}
		depth++
		forms++
		require.Equal(t, 1, depth, "a <form> opened inside another <form>")
	}
	assert.Equal(t, 0, depth)
	assert.Equal(t, 3, forms, "one save form plus one remove form per assigned set")

	for _, set := range props.AssignedSets {
		id := "remove-set-" + set.ID.String()
		assert.Contains(t, html, `form="`+id+`"`, "Remove set button for %s", set.Name)
		assert.Contains(t, html, `id="`+id+`"`, "remove form for %s", set.Name)
	}
}
