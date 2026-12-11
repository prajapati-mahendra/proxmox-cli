package proxmox

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// TaskStatuser reads task state. It is the only API method task polling needs.
type TaskStatuser interface {
	TaskStatus(ctx context.Context, upid string) (TaskStatus, error)
}

// WaitTask polls a task until it stops. It returns an error if the task exits with
// anything other than "OK", or if timeout elapses first. An empty upid is a no-op,
// for calls that complete synchronously. onPoll is called after each status check
// with the current task state (use TaskStatus.PctDone for progress).
func WaitTask(ctx context.Context, api TaskStatuser, upid string, timeout, interval time.Duration, onPoll func(TaskStatus)) error {
	if upid == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		st, err := api.TaskStatus(ctx, upid)
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return context.Canceled
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("task %s did not finish within %s", upid, timeout)
			}
			return err
		}
		if onPoll != nil {
			onPoll(st)
		}
		if !st.Running {
			if st.ExitStatus == "OK" {
				return nil
			}
			return fmt.Errorf("task failed: %s", st.ExitStatus)
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return context.Canceled
			}
			return fmt.Errorf("task %s did not finish within %s", upid, timeout)
		case <-ticker.C:
		}
	}
}
