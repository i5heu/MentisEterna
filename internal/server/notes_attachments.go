package server

import "fmt"

// loadNoteAttachments loads attachment metadata for a note from the database.
func (s *Server) loadNoteAttachments(noteID int64) ([]NoteFile, error) {
	rows, err := s.db.Query(`
		SELECT f.id, f.filename, f.mime_type, f.size_bytes
		FROM files f
		JOIN files_refs fr ON fr.file_id = f.id
		WHERE fr.note_id = ? AND fr.ref_kind IN ('attachment', 'inline') AND f.deleted_at IS NULL
	`, noteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var files []NoteFile
	for rows.Next() {
		var nf NoteFile
		if err := rows.Scan(&nf.ID, &nf.Filename, &nf.MimeType, &nf.SizeBytes); err != nil {
			return nil, err
		}
		nf.URL = fmt.Sprintf("/file/%d/%d", noteID, nf.ID)
		nf.IsImage = isImageMIME(nf.MimeType)
		nf.IsAudio = isAudioMIME(nf.MimeType)
		nf.IsVideo = isVideoMIME(nf.MimeType)
		files = append(files, nf)
	}
	return files, rows.Err()
}

// isImageMIME returns true if the given MIME type represents an image.
func isImageMIME(mimeType string) bool {
	switch mimeType {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/svg+xml", "image/bmp", "image/tiff":
		return true
	default:
		return false
	}
}

// isAudioMIME returns true if the given MIME type represents an audio file.
func isAudioMIME(mimeType string) bool {
	switch mimeType {
	case "audio/mpeg", "audio/wav", "audio/ogg", "audio/mp4", "audio/webm", "audio/flac", "audio/aac":
		return true
	default:
		return false
	}
}

// isVideoMIME returns true if the given MIME type represents a video file.
func isVideoMIME(mimeType string) bool {
	switch mimeType {
	case "video/mp4", "video/webm", "video/ogg":
		return true
	default:
		return false
	}
}
