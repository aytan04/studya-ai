package settings

// The request bodies of the settings endpoints. Their answers are user.Response.

// UpdateProfileRequest is the body of PATCH /settings/profile. Each field is a
// pointer, so a field the client did not send (nil) differs from one it sent
// empty. The email is not here on purpose: changing it needs the new address
// verified first, which is a flow of its own.
type UpdateProfileRequest struct {
	Name *string `json:"name" binding:"omitempty,max=100"`
}
