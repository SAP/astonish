package daemon

import (
	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
)

// Conversion helpers between store.ScheduledJob and scheduler.Job, used by
// the multi-tenant scheduler.

func storeJobToSchedulerJob(sj *store.ScheduledJob) *scheduler.Job {
	return &scheduler.Job{
		ID:   sj.ID,
		Name: sj.Name,
		Mode: scheduler.JobMode(sj.Mode),
		Schedule: scheduler.JobSchedule{
			Cron:     sj.Schedule.Cron,
			Timezone: sj.Schedule.Timezone,
		},
		Payload: scheduler.JobPayload{
			Flow:         sj.Payload.Flow,
			Params:       sj.Payload.Params,
			Instructions: sj.Payload.Instructions,
			BotID:        sj.Payload.BotID,
			BotScope:     sj.Payload.BotScope,
			BotRoutineID: sj.Payload.BotRoutineID,
		},
		Delivery: scheduler.JobDelivery{
			Channel:        sj.Delivery.Channel,
			Target:         sj.Delivery.Target,
			Mode:           scheduler.DeliveryMode(sj.Delivery.Mode),
			MemberIDs:      sj.Delivery.MemberIDs,
			ChannelFilter:  sj.Delivery.ChannelFilter,
			MemberChannels: sj.Delivery.MemberChannels,
		},
		OwnerID:             sj.OwnerID,
		Scope:               sj.Scope,
		TeamSlug:            sj.TeamSlug,
		Enabled:             sj.Enabled,
		CreatedAt:           sj.CreatedAt,
		LastRun:             sj.LastRun,
		LastStatus:          scheduler.JobStatus(sj.LastStatus),
		LastError:           sj.LastError,
		NextRun:             sj.NextRun,
		ConsecutiveFailures: sj.ConsecutiveFailures,
	}
}
