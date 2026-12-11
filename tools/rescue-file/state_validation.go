package main

import (
	"errors"
	"fmt"
	"sort"

	"github.com/Terru03/google-photos-takeout-helper/tools/internal/blocksize"
)

// validateState rejects impossible cursors and ranges before opening the
// destination for writing. Reverse-pass ranges can be in descending order.
func validateState(s *rescueState) error {
	if s.SourceSize < 0 || s.Offset < 0 || s.Offset > s.SourceSize ||
		s.ReverseOffset < 0 || s.ReverseOffset > s.SourceSize {
		return errors.New("offset outside source")
	}
	for _, ranges := range [][]byteRange{s.Ranges, s.NextRanges, s.FinalBad} {
		if err := validateRanges(ranges, s.SourceSize); err != nil {
			return err
		}
	}
	if s.Phase != "done" && len(s.FinalBad) != 0 {
		return errors.New("final bad ranges in unfinished phase")
	}
	if s.Phase != "refine" && (s.RangeIndex != 0 || s.RangeOffset != 0 || len(s.NextRanges) != 0) {
		return errors.New("refine cursor in non-refine phase")
	}

	switch s.Phase {
	case "coarse", "reverse":
		if s.BlockSize < blocksize.Min || s.BlockSize > blocksize.Max || s.BlockSize%512 != 0 {
			return errors.New("invalid coarse block size")
		}
		if s.Phase == "coarse" && s.ReverseOffset != 0 ||
			s.Phase == "reverse" && s.ReverseOffset < s.Offset {
			return errors.New("invalid reverse cursor")
		}
		for _, r := range s.Ranges {
			if r.Start+r.Size > s.Offset && (s.Phase != "reverse" || r.Start < s.ReverseOffset) {
				return errors.New("bad range outside processed region")
			}
		}
	case "refine":
		if s.BlockSize != 64*1024 && s.BlockSize != 4*1024 && s.BlockSize != 512 {
			return errors.New("invalid refine block size")
		}
		if s.RangeIndex < 0 || s.RangeIndex > len(s.Ranges) || s.RangeOffset < 0 {
			return errors.New("invalid refine cursor")
		}
		if s.RangeIndex == len(s.Ranges) {
			if s.RangeOffset != 0 {
				return errors.New("offset past final refine range")
			}
		} else if s.RangeOffset > s.Ranges[s.RangeIndex].Size {
			return errors.New("offset outside refine range")
		}
		processed := append([]byteRange(nil), s.Ranges[:s.RangeIndex]...)
		if s.RangeOffset > 0 {
			processed = append(processed, byteRange{Start: s.Ranges[s.RangeIndex].Start, Size: s.RangeOffset})
		}
		sort.Slice(processed, func(i, j int) bool { return processed[i].Start < processed[j].Start })
		for _, r := range s.NextRanges {
			i := sort.Search(len(processed), func(i int) bool {
				return processed[i].Start > r.Start
			}) - 1
			if i < 0 || r.Start+r.Size > processed[i].Start+processed[i].Size {
				return errors.New("next bad range outside refined region")
			}
		}
	case "done":
		if len(s.Ranges) != 0 || s.BlockSize != 512 {
			return errors.New("unfinished ranges or block size in done state")
		}
	default:
		return fmt.Errorf("unknown phase %q", s.Phase)
	}
	return nil
}

func validateRanges(ranges []byteRange, sourceSize int64) error {
	ordered := append([]byteRange(nil), ranges...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Start < ordered[j].Start })
	var end int64
	for _, r := range ordered {
		// Subtraction avoids overflow when checking a malformed range.
		if r.Start < end || r.Start < 0 || r.Start > sourceSize || r.Size <= 0 || r.Size > sourceSize-r.Start {
			return errors.New("invalid or overlapping byte range")
		}
		end = r.Start + r.Size
	}
	return nil
}
