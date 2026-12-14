package handlers

import (
	"errors"

	"github.com/lieranderl/moviestracker-app/internal/store"
)

// RenumberFiles moves what accounts keep about the files of the torrent hash
// (where they stopped, confirmed episodes) to where locate finds them in the
// engine the torrent was brought over to.
func (s *Server) RenumberFiles(hash string, locate store.Locate) error {
	return errors.Join(s.localProgress.Renumber(hash, locate), s.localMappings.Renumber(hash, locate))
}
