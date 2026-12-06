package engine

const (
	MaxCallEventQueueBytes = 1024 * 1024
	sizeOfCallEvent        = 128
)

func PublishCallEvent(tx *Mailbox[CallEvent], event CallEvent) bool {
	if tx == nil || event == nil {
		return false
	}
	queueCapacity, bounded := tx.Capacity()
	if !bounded {
		queueCapacity = defaultCallEventQueueCapacity
	}
	if queueCapacity < 1 {
		queueCapacity = 1
	}
	maxEventBytes := MaxCallEventQueueBytes / queueCapacity
	if sizeOfCallEvent+event.HeapBytes() > maxEventBytes {
		return false
	}
	return ForceSendCallEvent(tx, event)
}

func ForceSendCallEvent(tx *Mailbox[CallEvent], event CallEvent) bool {
	evicted, had, err := tx.ForceSend(event)
	if err != nil {
		return false
	}
	if had {
		if _, ok := evicted.(VideoKeyframeNeededEvent); ok {
			_, _, _ = tx.ForceSend(VideoKeyframeNeededEvent{})
			capacity, bounded := tx.Capacity()
			return !bounded || capacity > 1
		}
	}
	return true
}
