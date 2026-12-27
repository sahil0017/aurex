package engine

// Writable reports whether the transaction can change data. What a read
// transaction sees has been committed, so it is safe to keep in a cache.
func (tx *Tx) Writable() bool { return tx.writable }
