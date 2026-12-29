package response

// Message is the data of an answer that has only a sentence to say, such
// as {"message": "Workspace deleted"}: a delete, a logout, a password reset.
type Message struct {
	Message string `json:"message" example:"Workspace deleted"`
}
