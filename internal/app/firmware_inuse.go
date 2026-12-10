package app

import (
	"context"

	"github.com/hellwand/tasmofleet/internal/model"
)

// activeJobLister is the part of the job store the firmware cache needs.
type activeJobLister interface {
	ActiveJobs(ctx context.Context) ([]model.Job, error)
	ListArtifacts(ctx context.Context) ([]model.Artifact, error)
}

// jobsByArtifact tells the firmware cache which artifacts (as target or as
// tasmota-minimal) are held by active or queued OTA jobs, and by which job.
// The cache refuses to delete them and names the jobs.
//
// A job that installs an uploaded or built image names it by TargetCustom from
// the start, but TargetArtifact and MinimalArtifact stay 0 until planning
// finishes (EvPlanned), and the image cannot be downloaded again. So every
// artifact with the job's custom key (the upload and its minimal copy) is held
// from the moment the job exists until it is terminal (#1635).
func jobsByArtifact(st activeJobLister) func(context.Context) (map[model.ArtifactID][]model.JobID, error) {
	return func(ctx context.Context) (map[model.ArtifactID][]model.JobID, error) {
		jobs, err := st.ActiveJobs(ctx)
		if err != nil {
			return nil, err
		}
		used := map[model.ArtifactID][]model.JobID{}
		hold := func(id model.ArtifactID, job model.JobID) {
			if id == 0 {
				return
			}
			for _, h := range used[id] {
				if h == job {
					return
				}
			}
			used[id] = append(used[id], job)
		}
		byKey := map[string][]model.JobID{}
		for _, j := range jobs {
			hold(j.TargetArtifact, j.ID)
			hold(j.MinimalArtifact, j.ID)
			if j.TargetCustom != "" {
				byKey[j.TargetCustom] = append(byKey[j.TargetCustom], j.ID)
			}
		}
		if len(byKey) == 0 {
			return used, nil
		}
		arts, err := st.ListArtifacts(ctx)
		if err != nil {
			return nil, err
		}
		for _, a := range arts {
			for _, job := range byKey[a.Custom] { // Custom "" is never a key
				hold(a.ID, job)
			}
		}
		return used, nil
	}
}
