package review

// Models names the model for each call of a review: Hunt looks for
// Candidates, Verify checks them.
type Models struct{ Hunt, Verify string }

var DefaultModels = Models{Hunt: "claude-opus-5-6", Verify: "claude-opus-5-6"}
