package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ChannelSpec is what a channel is for. People write it, through their
// own clients; helpers only read it. A helper's home channel is the
// tinysystems.io/channel label on its Session, not a list here.
type ChannelSpec struct {
	// Title is the channel's name for people.
	// +optional
	// +kubebuilder:validation:MaxLength=80
	Title string `json:"title,omitempty"`
	// Topic says what the channel is for: the project, the repo, the
	// conventions. Every helper created in the channel starts with it.
	// +optional
	// +kubebuilder:validation:MaxLength=4000
	Topic string `json:"topic,omitempty"`
	// Archived hides the channel; nothing in it is deleted.
	// +optional
	Archived bool `json:"archived,omitempty"`
	// MCPServers are MCP servers every helper created in the channel
	// starts with, next to the greenhouse's own. Reached by address only:
	// a command would run inside every helper created in the channel,
	// whoever made it.
	// +kubebuilder:validation:XValidation:rule="self.all(m, !has(m.command))",message="a channel lists MCP servers by url only; commands go on the greenhouse"
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=8
	// +optional
	MCPServers []MCPServer `json:"mcpServers,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:printcolumn:name="Title",type=string,JSONPath=`.spec.title`
// +kubebuilder:printcolumn:name="Archived",type=boolean,JSONPath=`.spec.archived`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 40",message="a channel name is at most 40 characters"

// Channel is a group of helpers around one project in a greenhouse, with
// a topic they all start from.
type Channel struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec ChannelSpec `json:"spec,omitempty"`
}

// +kubebuilder:object:root=true

// ChannelList contains a list of Channel.
type ChannelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Channel `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Channel{}, &ChannelList{})
		return nil
	})
}
