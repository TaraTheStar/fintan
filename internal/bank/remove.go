// SPDX-License-Identifier: AGPL-3.0-or-later

package bank

// Removal is the person's, never the model's. No tool is handed these: a
// persona that could strike a record could be talked into forgetting what its
// person told it to keep. They are reached from the page a signed-in person
// uses to look at their own memory.

// Remove strikes one record by id, reporting whether it existed.
func (b *Bank) Remove(id int64) (bool, error) {
	res, err := b.db.Exec(`DELETE FROM records WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RemoveOrigin strikes every record a given origin added, returning how
// many went. It is what deleting a conversation calls: someone who deletes a
// chat expects what was remembered from it to go with it, and origin_session
// is the column that says which conversation each record came from.
func (b *Bank) RemoveOrigin(origin string) (int64, error) {
	if origin == "" {
		// An empty origin means "unknown", which is not a set anyone asked
		// to delete.
		return 0, nil
	}
	res, err := b.db.Exec(`DELETE FROM records WHERE origin_session = ?`, origin)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
