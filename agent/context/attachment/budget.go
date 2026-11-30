package attachment

// ImageBudget is the shared per-turn allowance for images: user message images
// and context references draw from the same pool so one message cannot exceed
// the upstream payload limit by adding four user images plus four references.
type ImageBudget struct {
	Images int
	Bytes  int
}

// NewImageBudget returns a clamped budget. Negative values are treated as zero.
func NewImageBudget(maxImages, maxBytes int) ImageBudget {
	if maxImages < 0 {
		maxImages = 0
	}
	if maxBytes < 0 {
		maxBytes = 0
	}
	return ImageBudget{Images: maxImages, Bytes: maxBytes}
}

// RemainingImageBudget subtracts the images already present in the user's own
// message (each size is the data-URL length) from the turn budget.
func RemainingImageBudget(userImageSizes []int, maxImages, maxBytes int) ImageBudget {
	budget := NewImageBudget(maxImages, maxBytes)
	for _, size := range userImageSizes {
		budget.Images--
		budget.Bytes -= size
	}
	budget.clamp()
	return budget
}

// Empty reports whether no more images can be attached.
func (b ImageBudget) Empty() bool {
	return b.Images <= 0 || b.Bytes <= 0
}

// Take reserves one image of size bytes. It returns the updated budget and
// whether the reservation succeeded; a failed reservation leaves b unchanged.
func (b ImageBudget) Take(size int) (ImageBudget, bool) {
	if b.Empty() || size > b.Bytes {
		return b, false
	}
	b.Images--
	b.Bytes -= size
	return b, true
}

func (b *ImageBudget) clamp() {
	if b.Images < 0 {
		b.Images = 0
	}
	if b.Bytes < 0 {
		b.Bytes = 0
	}
}
