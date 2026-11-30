package coffee

import (
	"context"
	"fmt"
)

func (s *beanjaminCoffee) runCupFlow(ctx context.Context, count int) (map[string]any, error) {
	cancelCtx, err := s.lease.claimManual("run_cup_flow")
	if err != nil {
		return nil, err
	}
	defer s.lease.release()
	defer s.startDirectRun(ctx, cancelCtx, "run_cup_flow")()

	logger := s.logger

	if err := s.refreshFrameSystemIfClean(ctx); err != nil {
		return nil, fmt.Errorf("run_cup_flow: refresh frame system: %w", err)
	}

	logger.Infof("run_cup_flow: starting %d iteration(s) (assumes portafilter physically removed)", count)
	for i := 1; i <= count; i++ {
		s.setStep(fmt.Sprintf("Cup flow %d/%d", i, count))
		logger.Infof("run_cup_flow: iteration %d/%d — pick cup + set under machine", i, count)
		if err := s.setCupForCoffee(ctx, cancelCtx); err != nil {
			return nil, fmt.Errorf("run_cup_flow: iteration %d/%d: pickup: %w", i, count, err)
		}
		logger.Infof("run_cup_flow: iteration %d/%d — retrieve from machine + place on shelf", i, count)
		if _, err := s.placeFullCupOnShelf(ctx, cancelCtx); err != nil {
			return nil, fmt.Errorf("run_cup_flow: iteration %d/%d: place-on-shelf: %w", i, count, err)
		}
	}

	homeStep := Step{PoseName: "home", PoseSwitch: s.filterSw}
	if err := s.executeStep(ctx, cancelCtx, homeStep); err != nil {
		return nil, fmt.Errorf("run_cup_flow: home: %w", err)
	}

	logger.Infof("run_cup_flow: complete (%d iteration(s))", count)
	return map[string]any{"status": "complete", "iterations": count}, nil
}
