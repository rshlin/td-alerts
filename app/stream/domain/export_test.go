package domain

// Len returns the number of symbols held.
func (b *Book) Len() int { return len(b.items) }
