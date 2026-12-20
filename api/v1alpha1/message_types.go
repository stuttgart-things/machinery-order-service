package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// MessageSpec is one message about an order (#73), the same the service
// pitches to homerun2 (#72). The controller writes it once; only the read
// marks in the status change.
type MessageSpec struct {
	// OrderID is the order the message is about; the Message is owned by
	// the Order and goes with it.
	OrderID string `json:"orderId"`
	// Recipient is who the message is for: user:default/<name> or
	// group:default/<team> (the order's owner, else its orderer).
	Recipient string `json:"recipient"`
	// RequestedBy is the order's orderer, who also sees the message.
	// +optional
	RequestedBy string `json:"requestedBy,omitempty"`
	// Phase is the order phase the message is about.
	Phase Phase `json:"phase"`
	// Event is the timeline entry's event (AwaitingApproval, Approved,
	// ...), empty for a phase change.
	// +optional
	Event string `json:"event,omitempty"`
	Title string `json:"title"`
	// Text is Markdown.
	// +kubebuilder:validation:MaxLength=20000
	Text string `json:"text"`
	// Severity is info, success, warning or error.
	// +optional
	Severity string `json:"severity,omitempty"`
	// URL is the pull request or the order page.
	// +optional
	URL  string      `json:"url,omitempty"`
	Time metav1.Time `json:"time"`
}

// MessageStatus holds the read marks.
type MessageStatus struct {
	// DoneAt is set by the controller when the message asks for something
	// that no longer waits: "waiting for approval" once the order is
	// approved, rejected, cancelled or moved on (#113). A done message
	// counts as read for everyone.
	// +optional
	DoneAt *metav1.Time `json:"doneAt,omitempty"`
	// ReadBy are the users (user:default/<name>) who marked the message
	// read; a group message is read per member.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	ReadBy []string `json:"readBy,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=msg
// +kubebuilder:printcolumn:name="Order",type=string,JSONPath=`.spec.orderId`
// +kubebuilder:printcolumn:name="Recipient",type=string,JSONPath=`.spec.recipient`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.spec.phase`
// +kubebuilder:printcolumn:name="Title",type=string,JSONPath=`.spec.title`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Message is a message about an order in the service's inbox (#73).
type Message struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   MessageSpec   `json:"spec,omitempty"`
	Status MessageStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// MessageList is a list of Messages.
type MessageList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Message `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Message{}, &MessageList{})
}
