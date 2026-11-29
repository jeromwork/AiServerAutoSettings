package platform

// PowerEvent — событие питания ОС: уход в сон/гибернацию и пробуждение.
type PowerEvent int

const (
	PowerSuspend PowerEvent = iota + 1
	PowerResume
)

func (e PowerEvent) String() string {
	switch e {
	case PowerSuspend:
		return "suspend"
	case PowerResume:
		return "resume"
	}
	return "unknown"
}
