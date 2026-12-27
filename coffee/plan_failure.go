package coffee

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.viam.com/rdk/motionplan"
	"go.viam.com/rdk/motionplan/armplanning"
)

const planDiagnosisTimeout = 3 * time.Second

// stuckMotionReason plans the motion a sequence never solved on its own, from
// where the motion before it ended: PlanMotionSequence reports only that it
// gave up, not why. It returns nil when that motion plans on its own or the run
// was cancelled.
func (s *beanjaminCoffee) stuckMotionReason(ctx context.Context, req *armplanning.PlanRequest) error {
	planCtx, cancel := context.WithTimeout(ctx, planDiagnosisTimeout)
	defer cancel()
	_, _, err := armplanning.PlanMotion(planCtx, s.activeOrderLogger(), req)
	if err == nil || ctx.Err() != nil {
		return nil
	}
	return s.planFailureReason(ctx, req, err)
}

// planFailureReason rewords why req failed to plan with err. When err names no
// collision and req constrains its path, it plans the same goal as a free move
// to tell a target the arm cannot take from a path it cannot follow.
func (s *beanjaminCoffee) planFailureReason(ctx context.Context, req *armplanning.PlanRequest, err error) error {
	reason, named := collisionReason(err)
	if named || ctx.Err() != nil || !constrainsPath(req.Constraints) {
		return reason
	}
	free := *req
	free.Goals = req.Goals[len(req.Goals)-1:]
	free.Constraints = &motionplan.Constraints{CollisionSpecification: req.Constraints.CollisionSpecification}
	freeCtx, cancel := context.WithTimeout(ctx, planDiagnosisTimeout)
	defer cancel()
	_, _, freeErr := armplanning.PlanMotion(freeCtx, s.activeOrderLogger(), &free)
	if freeErr == nil {
		return fmt.Errorf("the target can be reached, but not along the straight or level path this move must keep (%w)", reason)
	}
	if freeReason, named := collisionReason(freeErr); named {
		return freeReason
	}
	return reason
}

func constrainsPath(c *motionplan.Constraints) bool {
	return c != nil && len(c.LinearConstraint)+len(c.PseudolinearConstraint)+len(c.OrientationConstraint) > 0
}

var plannerCollision = regexp.MustCompile(`(?:\w+ constraint: )?violation between (.+?) and (.+?) geometries`)

// collisionReason rewords a planner error that names colliding geometries as
// "A and B would collide", with the names allowed_collisions uses; named is false, and
// err comes back as it was, when it names none.
func collisionReason(err error) (reason error, named bool) {
	var ik *armplanning.IkConstraintError
	if !errors.As(err, &ik) {
		if !plannerCollision.MatchString(err.Error()) {
			return err, false
		}
		return errors.New(sayCollision(err.Error())), true
	}
	failures := slices.SortedFunc(maps.Keys(ik.FailuresByType), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(ik.FailuresByType[b]), len(ik.FailuresByType[a])), cmp.Compare(a, b))
	})
	parts := make([]string, len(failures))
	for i, f := range failures {
		named = named || plannerCollision.MatchString(f)
		parts[i] = fmt.Sprintf("%s (%.0f%%)", sayCollision(f), 100*float64(len(ik.FailuresByType[f]))/float64(ik.Count))
	}
	if !named {
		return err, false
	}
	return fmt.Errorf("every way to reach the target is blocked: %s", strings.Join(parts, ", ")), true
}

func sayCollision(planner string) string {
	return plannerCollision.ReplaceAllStringFunc(planner, func(match string) string {
		pair := plannerCollision.FindStringSubmatch(match)
		return partName(pair[1]) + " and " + partName(pair[2]) + " would collide"
	})
}

func partName(geometry string) string {
	return strings.TrimSuffix(strings.TrimSuffix(geometry, ":"), originFrameName(""))
}
