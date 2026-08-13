package domain

func SessionTransitionAllowed(from, to SessionState) bool {
	allowed := map[SessionState]map[SessionState]bool{
		SessionCreating: {SessionActive: true, SessionFailed: true, SessionClosing: true},
		SessionActive:   {SessionPaused: true, SessionClosing: true, SessionFailed: true},
		SessionPaused:   {SessionActive: true, SessionClosing: true, SessionFailed: true},
		SessionClosing:  {SessionClosed: true, SessionFailed: true},
	}
	return from != to && allowed[from][to]
}

func RequestTransitionAllowed(from, to RequestState) bool {
	allowed := map[RequestState]map[RequestState]bool{
		RequestAccepted:     {RequestRunning: true, RequestCancelled: true, RequestFailed: true},
		RequestRunning:      {RequestWaitingInput: true, RequestCompleted: true, RequestCancelled: true, RequestFailed: true},
		RequestWaitingInput: {RequestRunning: true, RequestCancelled: true, RequestFailed: true},
	}
	return from != to && allowed[from][to]
}

func AttemptTransitionAllowed(from, to AttemptState) bool {
	allowed := map[AttemptState]map[AttemptState]bool{
		AttemptProvisioning:  {AttemptBooting: true, AttemptStopped: true, AttemptLost: true},
		AttemptBooting:       {AttemptRunning: true, AttemptStopped: true, AttemptLost: true},
		AttemptRunning:       {AttemptCheckpointing: true, AttemptStopped: true, AttemptLost: true},
		AttemptCheckpointing: {AttemptRunning: true, AttemptStopped: true, AttemptLost: true},
	}
	return from != to && allowed[from][to]
}
