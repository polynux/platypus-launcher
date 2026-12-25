package settings

// Every setter changes s.data, saves, and puts the change back when the save
// fails, so memory never says what the file doesn't. The set and drop
// functions make one change and return how to undo it.

// saveOr saves, and undoes the changes when that fails. Callers hold s.mu.
func (s *Store) saveOr(putBack ...func()) error {
	err := s.save()
	if err != nil {
		for _, undo := range putBack {
			undo()
		}
	}
	return err
}

func set[V any](field *V, v V) (putBack func()) {
	prev := *field
	*field = v
	return func() { *field = prev }
}

func setRow[V any](rows *map[string]V, id string, v V) (putBack func()) {
	prev, had := (*rows)[id]
	if *rows == nil {
		*rows = map[string]V{}
	}
	(*rows)[id] = v
	return func() {
		if had {
			(*rows)[id] = prev
		} else {
			delete(*rows, id)
		}
	}
}

func dropRow[V any](rows map[string]V, id string) (putBack func()) {
	prev, had := rows[id]
	delete(rows, id)
	return func() {
		if had {
			rows[id] = prev
		}
	}
}

// saveField saves one setting.
func saveField[V any](s *Store, field *V, v V) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveOr(set(field, v))
}

// saveRow saves one game's or plugin's row of a setting.
func saveRow[V any](s *Store, rows *map[string]V, id string, v V) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveOr(setRow(rows, id, v))
}

// forgetRow removes one row; one that isn't there is not an error.
func forgetRow[V any](s *Store, rows *map[string]V, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := (*rows)[id]; !ok {
		return nil
	}
	return s.saveOr(dropRow(*rows, id))
}
