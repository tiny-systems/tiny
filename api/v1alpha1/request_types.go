package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// RequestKind says what the asking session wants from the other.
type RequestKind string

const (
	RequestBug      RequestKind = "bug"
	RequestFeature  RequestKind = "feature"
	RequestQuestion RequestKind = "question"
)

// RequestState is where a request stands in its life.
type RequestState string

const (
	StateOpen      RequestState = "open"
	StateProposed  RequestState = "proposed"
	StateAgreed    RequestState = "agreed"
	StateBuilding  RequestState = "building"
	StateDelivered RequestState = "delivered"
	StateClosed    RequestState = "closed"
)

// Intent is what one message does to the thread.
type Intent string

const (
	IntentComment  Intent = "comment"
	IntentPropose  Intent = "propose"
	IntentAccept   Intent = "accept"
	IntentAnswer   Intent = "answer"
	IntentDeliver  Intent = "deliver"
	IntentReopen   Intent = "reopen"
	IntentDecline  Intent = "decline"
	IntentRedirect Intent = "redirect"
)

// Side is which party wrote a message.
type Side string

const (
	SideFrom Side = "from"
	SideTo   Side = "to"
)

// RequestParty is one end of a request: a session, the person who owns
// it, and what it is about.
type RequestParty struct {
	// Session is the session's name.
	// +optional
	Session string `json:"session,omitempty"`
	// Owner is the person the session works for.
	// +optional
	Owner string `json:"owner,omitempty"`
	// About is what the session's collaboration says it is for.
	// +optional
	About string `json:"about,omitempty"`
}

// RequestSpec is what was asked, and of whom. Immutable in spirit: the
// thread lives in status.
type RequestSpec struct {
	// From is the asking session.
	From RequestParty `json:"from"`
	// To is the session asked.
	To RequestParty `json:"to"`
	// Kind of request.
	// +kubebuilder:validation:Enum=bug;feature;question
	Kind RequestKind `json:"kind"`
	// Title is the request in one line.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=200
	Title string `json:"title"`
}

// RequestMessage is one turn in the thread.
type RequestMessage struct {
	// ID of the message, unique in the thread.
	ID string `json:"id"`
	// Side wrote it.
	// +kubebuilder:validation:Enum=from;to
	Side Side `json:"side"`
	// Intent is what it does to the thread.
	// +kubebuilder:validation:Enum=comment;propose;accept;answer;deliver;reopen;decline;redirect
	Intent Intent `json:"intent"`
	// Text of the message.
	// +kubebuilder:validation:MaxLength=4000
	Text string `json:"text"`
	// Needs is the content version a reader must know to show this
	// message as meant (see ContentVersion); one that knows less shows
	// Text and says a newer app shows it properly.
	// +optional
	Needs int `json:"needs,omitempty"`
	// Options offered, when the message asks for a choice.
	// +kubebuilder:validation:MaxItems=10
	// +optional
	Options []string `json:"options,omitempty"`
	// Chosen is the option picked, on an answer.
	// +optional
	Chosen string `json:"chosen,omitempty"`
	// ApprovedBy is the person who approved the message, when one did.
	// +optional
	ApprovedBy string `json:"approvedBy,omitempty"`
	// At is when it was written.
	// +optional
	At metav1.Time `json:"at,omitempty"`
	// Link points at the work a delivery refers to.
	// +optional
	Link string `json:"link,omitempty"`
	// Accepts is the ID of the proposal message an accept accepts.
	// +optional
	Accepts string `json:"accepts,omitempty"`
}

// RequestStatus is the thread and where it stands.
type RequestStatus struct {
	// State of the request.
	// +optional
	State RequestState `json:"state,omitempty"`
	// Resolution says how a closed request ended.
	// +kubebuilder:validation:Enum=done;answered;declined;handled
	// +optional
	Resolution string `json:"resolution,omitempty"`
	// HandledIn names the request that took over, on a redirect.
	// +optional
	HandledIn string `json:"handledIn,omitempty"`
	// Messages is the thread, oldest first.
	// +kubebuilder:validation:MaxItems=200
	// +optional
	Messages []RequestMessage `json:"messages,omitempty"`
	// Plan is the agreed plan, once a proposal is accepted.
	// +optional
	Plan string `json:"plan,omitempty"`
	// PendingProposal is the ID of the proposal awaiting an answer.
	// +optional
	PendingProposal string `json:"pendingProposal,omitempty"`
	// Delivered is what was delivered.
	// +optional
	Delivered string `json:"delivered,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="From",type=string,JSONPath=`.spec.from.session`
// +kubebuilder:printcolumn:name="To",type=string,JSONPath=`.spec.to.session`
// +kubebuilder:printcolumn:name="State",type=string,JSONPath=`.status.state`
// +kubebuilder:printcolumn:name="Title",type=string,JSONPath=`.spec.title`

// Request is a turn-taking thread between two sessions: one asks, the
// other answers, proposes, delivers.
type Request struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RequestSpec   `json:"spec,omitempty"`
	Status RequestStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RequestList contains a list of Request.
type RequestList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Request `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Request{}, &RequestList{})
		return nil
	})
}
