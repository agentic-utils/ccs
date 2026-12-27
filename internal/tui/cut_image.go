package tui

import "strconv"

// cutImages lists the files behind the markers touched by the byte
// range [lo,hi). Include partial cuts, such as Ctrl+W inside a marker.
// The same image number can name a different file in another draft.
func (m model) cutImages(text string, lo, hi int) []pastedImage {
	box := m.pasted[m.selectedSession()]
	if box == nil || len(box.images) == 0 {
		return nil
	}
	var files []pastedImage
	for _, span := range imagePlaceholder.FindAllStringSubmatchIndex(text, -1) {
		if span[1] <= lo || span[0] >= hi {
			continue
		}
		n, err := strconv.Atoi(text[span[2]:span[3]])
		if err != nil {
			continue
		}
		for _, image := range box.images {
			if image.n == n {
				files = append(files, image)
				break
			}
		}
	}
	return files
}
