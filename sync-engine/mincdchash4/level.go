package mincdchash4

// A level identifies a search implementation. Architecture files define levels
// above generic.
type level uint8

const generic level = 0

func (l level) String() string { return levelNames[l] }
