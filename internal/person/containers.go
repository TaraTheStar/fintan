// SPDX-License-Identifier: AGPL-3.0-or-later

package person

// UseContainer records that a conversation's container is being used now.
// It is called before the use, so that a removal deciding at that moment
// sees it.
func (s *Store) UseContainer(conversation string) error {
	_, err := s.db.Exec(`UPDATE conversations SET container_used_at = ? WHERE id = ?`, s.stamp(), conversation)
	return err
}

// FoundContainer records a container that was found on the machine with no
// use of it written down. It counts as used now, so that it is kept as long
// as any other.
func (s *Store) FoundContainer(conversation string) error {
	_, err := s.db.Exec(`UPDATE conversations SET container_used_at = ? WHERE id = ? AND container_used_at IS NULL`, s.stamp(), conversation)
	return err
}

// ContainerRemoved records that a conversation's container was removed for
// going unused.
func (s *Store) ContainerRemoved(conversation string) error {
	_, err := s.db.Exec(`UPDATE conversations SET container_used_at = NULL, container_gone = 1 WHERE id = ?`, conversation)
	return err
}

// TakeContainerGone reports whether a conversation's earlier container was
// removed for going unused, and answers so once.
func (s *Store) TakeContainerGone(conversation string) (bool, error) {
	res, err := s.db.Exec(`UPDATE conversations SET container_gone = 0 WHERE id = ? AND container_gone = 1`, conversation)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
