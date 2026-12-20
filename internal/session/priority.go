package session

func normalizePriority(p Priority) Priority {
	if p == PriorityBackground {
		return PriorityBackground
	}
	return PriorityInteractive
}

func (s *Service) queueKey(p Priority) string {
	return s.redis.Key(QueueName(s.queueName, p))
}
