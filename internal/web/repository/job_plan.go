package repository

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"

	"github.com/foxzi/sendry/internal/web/models"
)

// What a launch is built from, shared by the panel's launch form and the MCP
// launch tools, so both validate and split recipients the same way.

// Server distribution strategies of a launch.
const (
	StrategyRoundRobin = "round-robin"
	StrategyRandom     = "random"
	StrategyWeighted   = "weighted"
)

// MaxABWaitDays is the longest wait before the winner of an A/B test is sent.
const MaxABWaitDays = 30

// ValidStrategy reports whether s is a known distribution strategy.
func ValidStrategy(s string) bool {
	return s == StrategyRoundRobin || s == StrategyRandom || s == StrategyWeighted
}

// ABTestError is an A/B test setting a launch must be refused for; Message is
// shown to the person.
type ABTestError struct{ Message string }

func (e *ABTestError) Error() string { return e.Message }

// ABInput is the A/B test settings of a launch as asked for.
type ABInput struct {
	Percent int    // the test part, percent
	Metric  string // models.ABMetricOpens or models.ABMetricClicks
	Manual  bool   // the winner is picked by a person
	Days    int    // wait before an automatic pick, days part
	Hours   int    // and hours part
}

// CheckABTest validates the A/B test of a launch for the campaign: at least
// two versions, its metric must be tracked, the test part and the wait must be
// in range. hasOrigin tells whether tracking links can be built at all.
func CheckABTest(c *models.Campaign, versions int, ab ABInput, hasOrigin bool) *ABTestError {
	if versions < 2 {
		return &ABTestError{"An A/B test needs at least two versions of the email"}
	}
	if ab.Percent < models.ABTestPercentMin || ab.Percent > models.ABTestPercentMax {
		return &ABTestError{fmt.Sprintf("The test part must be between %d%% and %d%%", models.ABTestPercentMin, models.ABTestPercentMax)}
	}
	switch ab.Metric {
	case models.ABMetricOpens:
		if !c.TrackOpens || !hasOrigin {
			return &ABTestError{"Opens are not tracked for this campaign: the winner cannot be picked by opens"}
		}
	case models.ABMetricClicks:
		if !c.TrackClicks || !hasOrigin {
			return &ABTestError{"Clicks are not tracked for this campaign: the winner cannot be picked by clicks"}
		}
	default:
		return &ABTestError{"Choose how the winner is picked: by opens or by clicks"}
	}
	if !ab.Manual {
		if ab.Days < 0 || ab.Days > MaxABWaitDays || ab.Hours < 0 || ab.Hours > 23 {
			return &ABTestError{"Invalid wait before the winner is sent"}
		}
		if ab.Days == 0 && ab.Hours == 0 {
			return &ABTestError{"Wait at least an hour before the winner is sent"}
		}
	}
	return nil
}

// NewABTest is the A/B test of the job to create from checked settings.
func NewABTest(ab ABInput) models.ABTest {
	t := models.ABTest{TestPercent: ab.Percent, Metric: ab.Metric, Manual: ab.Manual}
	if !t.Manual {
		t.WaitMinutes = (ab.Days*24 + ab.Hours) * 60
	}
	return t
}

// ABTestPart picks the recipients of the test part of an A/B test at random:
// percent of n, at least one per version, and at least one left for the final
// part. Too few recipients for that is an *ABTestError.
func ABTestPart(n, versions, percent int) ([]bool, error) {
	if n < versions+1 {
		return nil, &ABTestError{fmt.Sprintf("Too few recipients for an A/B test: at least %d are needed", versions+1)}
	}
	size := int(math.Round(float64(n) * float64(percent) / 100))
	size = min(max(size, versions), n-1)
	inTest := make([]bool, n)
	for _, i := range rand.Perm(n)[:size] {
		inTest[i] = true
	}
	return inTest, nil
}

// ServerPicker returns a function that yields server indexes for the job
// items: plain rotation, uniformly random, or in proportion to the weights
// (by server name).
func ServerPicker(strategy string, servers []string, weights map[string]int) func() int {
	switch strategy {
	case StrategyRandom:
		return func() int { return rand.IntN(len(servers)) }
	case StrategyWeighted:
		w := make([]int, len(servers))
		for i, name := range servers {
			w[i] = weights[name]
		}
		return SmoothWeightedPicker(w)
	default:
		return SmoothWeightedPicker(make([]int, len(servers)))
	}
}

// SmoothWeightedPicker returns a function that yields indexes in proportion
// to the weights, deterministically (smooth weighted round-robin):
// weights 3:1 give 0,0,1,0, 0,0,1,0, ...; equal weights give plain rotation.
// An index with weight <= 0 is never picked, unless no weight is positive,
// then all are rotated equally.
func SmoothWeightedPicker(in []int) func() int {
	weights := make([]int, len(in))
	total := 0
	for i, w := range in {
		if w > 0 {
			weights[i] = w
			total += w
		}
	}
	if total == 0 {
		for i := range weights {
			weights[i] = 1
		}
		total = len(weights)
	}

	current := make([]int, len(weights))
	return func() int {
		best := 0
		for i, w := range weights {
			current[i] += w
			if current[i] > current[best] {
				best = i
			}
		}
		current[best] -= total
		return best
	}
}

// ErrNoActiveRecipients: the list (or the segment of it) has nobody to send to.
var ErrNoActiveRecipients = errors.New("no active recipients")

// LaunchPlanSpec says what to build the items of a launch from.
type LaunchPlanSpec struct {
	ListID  string
	From    string          // sender address, the delivery rules depend on its domain
	Segment *models.Segment // nil: the whole list
	Limit   int             // dry-run limit; 0 = all
	// Variants are the active versions, Servers the servers to use; both
	// must not be empty
	Variants []models.CampaignVariant
	Servers  []string
	Strategy string
	Weights  map[string]int // server weights of the weighted strategy
	AB       models.ABTest
}

// LaunchPlan is the items of a launch with the counts shown to the person.
type LaunchPlan struct {
	Items        []models.SendJobItem
	Recipients   int // active recipients that will be sent to
	Unsubscribed int // unsubscribed ones passed over (skipped items)
}

// PlanLaunch builds the items of a launch from the recipient list (narrowed by
// the segment, if any): one per active recipient (up to the limit) with the
// version and server assigned, and skipped items for the unsubscribed ones
// passed over. The items have no JobID yet. A list without active recipients
// is ErrNoActiveRecipients. With an A/B test only a random test part of the
// recipients gets the versions, evenly whatever their weights; the rest are
// held items of the final part, without a version until the winner is picked
// (too few recipients for that is an *ABTestError).
func (r *RecipientRepository) PlanLaunch(spec LaunchPlanSpec) (*LaunchPlan, error) {
	recipients, unsubscribed, err := r.JobRecipients(spec.ListID, spec.Segment, spec.Limit)
	if err != nil {
		return nil, err
	}
	if len(recipients) == 0 {
		return nil, ErrNoActiveRecipients
	}
	var inTest []bool // nil: everybody is in the test part
	if spec.AB.Enabled() {
		if inTest, err = ABTestPart(len(recipients), len(spec.Variants), spec.AB.TestPercent); err != nil {
			return nil, err
		}
	}
	rules, err := listDeliveryRules(r.db)
	if err != nil {
		return nil, err
	}
	// versions are split evenly, with or without a test (a test compares them
	// on equal groups, and each gets at least one recipient)
	items := BuildJobItems(recipients, unsubscribed, JobItemPlan{
		Variants: spec.Variants,
		Servers:  spec.Servers,
		From:     spec.From,
		Rules:    rules,
		ServerPicker: func(servers []string) func() int {
			return ServerPicker(spec.Strategy, servers, spec.Weights)
		},
		NextVariant: SmoothWeightedPicker(make([]int, len(spec.Variants))),
		InTest:      inTest,
	})
	return &LaunchPlan{Items: items, Recipients: len(recipients), Unsubscribed: len(unsubscribed)}, nil
}
