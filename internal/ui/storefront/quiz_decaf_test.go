package storefront

import (
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// The ads-launch gate: "taking it once for each result shows only the
// 'Decaf. I like sleeping.' answer leads to Cascadia. Every other path ends
// on a caffeinated coffee."

func quizCard(slug, roast string, decaf bool) SubscriptionProductCard {
	return SubscriptionProductCard{
		Product: domain.Product{ID: uuid.New(), Slug: slug, Title: slug},
		Coffee:  &CoffeeAttrs{RoastLevel: roast, IsDecaf: decaf},
	}
}

// productionShelf is the live subscribable lineup. Cloud 9 sits ahead of
// Bike Blend so a roast-level fallback can't pass for the Cruiser's named match.
func productionShelf() []SubscriptionProductCard {
	return []SubscriptionProductCard{
		quizCard("cascadia", "medium", true),
		quizCard("rev-it-up", "blonde", false),
		quizCard("ethiopia", "light", false),
		quizCard("chop-top", "dark", false),
		quizCard("2-stroke", "medium-dark", false),
		quizCard("guatemala", "medium-dark", false),
		quizCard("cloud-9", "medium", false),
		quizCard("bike-blend", "medium", false),
	}
}

func slugOf(c *SubscriptionProductCard) string {
	if c == nil {
		return ""
	}
	return c.Product.Slug
}

func TestQuizMatchesTheSpecsCoffees(t *testing.T) {
	recs := quizRecommendations(productionShelf())
	assert.Equal(t, "chop-top", slugOf(recs[quizGreaser]))
	assert.Equal(t, "bike-blend", slugOf(recs[quizCruiser]), "the Cruiser is never Cascadia")
	assert.Equal(t, "ethiopia", slugOf(recs[quizFirecracker]))
	assert.Equal(t, "2-stroke", slugOf(recs[quizNightOwl]))
	assert.Equal(t, "cascadia", slugOf(recs[quizSleeper]))
}

func TestQuizNeverOffersDecafToAScoredResult(t *testing.T) {
	// Named coffees gone; the decaf is the only medium left, and the shelf
	// leads with it. Scored results must still skip it.
	shelf := []SubscriptionProductCard{
		quizCard("cascadia", "medium", true),
		quizCard("house", "medium-light", false),
	}
	recs := quizRecommendations(shelf)
	for _, key := range quizArchetypeOrder {
		assert.Equal(t, "house", slugOf(recs[key]), "%s falls back to a caffeinated coffee", key)
	}
	assert.Equal(t, "cascadia", slugOf(recs[quizSleeper]))

	// Only decaf on the shelf: scored results get the browse fallback, not it.
	recs = quizRecommendations([]SubscriptionProductCard{quizCard("cascadia", "medium", true)})
	for _, key := range quizArchetypeOrder {
		assert.Nil(t, recs[key], "%s must not be sent to the decaf", key)
	}

	// No decaf on the shelf: The Sleeper gets the browse fallback, not a
	// caffeinated coffee.
	recs = quizRecommendations([]SubscriptionProductCard{quizCard("chop-top", "dark", false)})
	assert.Nil(t, recs[quizSleeper])
}

func TestQuizOnlyTheDecafAnswerLeadsToTheSleeper(t *testing.T) {
	var sleeperAnswers []string
	for qi, q := range quizQuestions() {
		for _, a := range q.Answers {
			if a.Key == quizSleeper {
				sleeperAnswers = append(sleeperAnswers, a.Label)
				assert.Equal(t, 3, qi, "the decaf answer is question 4")
				continue
			}
			assert.Contains(t, quizArchetypeOrder, a.Key, "every other answer is scored")
		}
	}
	assert.Equal(t, []string{"Decaf. I like sleeping."}, sleeperAnswers)

	var keys []string
	for _, a := range quizArchetypes() {
		keys = append(keys, a.Key)
		assert.NotEmpty(t, quizMatchSlugs[a.Key], "%s names its coffee", a.Key)
	}
	assert.Equal(t, append(append([]string{}, quizArchetypeOrder...), quizSleeper), keys)
}

// TestQuizScriptPlaysEachPath runs the page's own Alpine component in Node and
// takes the quiz once per result, the way the launch gate does by hand.
func TestQuizScriptPlaysEachPath(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	html := renderTo(t, QuizContent(QuizProps{Cards: productionShelf()}))
	script := regexp.MustCompile(`(?s)<script>(.*?function coffeeQuiz\(\).*?)</script>`).FindStringSubmatch(html)
	require.Len(t, script, 2, "the quiz script renders")
	order := regexp.MustCompile(`data-order="([^"]*)"`).FindStringSubmatch(html)
	require.Len(t, order, 2, "the tie-break order renders")
	assert.Equal(t, strings.Join(quizArchetypeOrder, " "), order[1])

	// Each path: the answer key picked at each step, in order.
	paths := map[string][]string{
		quizGreaser:     {"greaser", "greaser", "greaser", "greaser", "greaser", "greaser"},
		quizCruiser:     {"cruiser", "cruiser", "cruiser", "cruiser", "cruiser", "cruiser"},
		quizFirecracker: {"firecracker", "firecracker", "firecracker", "firecracker", "firecracker", "firecracker"},
		quizNightOwl:    {"nightowl", "nightowl", "nightowl", "greaser", "nightowl", "nightowl"},
		quizSleeper:     {"greaser", "greaser", "greaser", "sleeper"},
		// A tie between four scored results goes to the first in order.
		"tie": {"nightowl", "firecracker", "cruiser", "greaser", "nightowl", "greaser"},
	}
	pathsJSON, err := json.Marshal(paths)
	require.NoError(t, err)

	harness := script[1] + `
const paths = ` + string(pathsJSON) + `;
const out = {};
for (const [name, picks] of Object.entries(paths)) {
  const q = coffeeQuiz();
  q.$root = { dataset: { total: '6', order: ` + "`" + order[1] + "`" + ` } };
  q.$nextTick = () => {};
  q.init();
  for (const k of picks) { if (!q.done) q.pick(k); }
  out[name] = { done: q.done, result: q.result, answered: q.history.length };
}
console.log(JSON.stringify(out));
`
	cmd := exec.CommandContext(context.Background(), node, "-e", harness)
	raw, err := cmd.CombinedOutput()
	require.NoError(t, err, string(raw))

	var got map[string]struct {
		Done     bool   `json:"done"`
		Result   string `json:"result"`
		Answered int    `json:"answered"`
	}
	require.NoError(t, json.Unmarshal(raw, &got), string(raw))

	for _, key := range []string{quizGreaser, quizCruiser, quizFirecracker, quizNightOwl} {
		assert.True(t, got[key].Done, key)
		assert.Equal(t, key, got[key].Result)
		assert.Equal(t, 6, got[key].Answered, "%s answers all six questions", key)
	}
	assert.Equal(t, quizSleeper, got[quizSleeper].Result, "the decaf answer wins outright")
	assert.Equal(t, 4, got[quizSleeper].Answered, "and ends the quiz at question 4")
	assert.Equal(t, quizGreaser, got["tie"].Result)
}
