package v1alpha1

// ContentVersion is the newest content this API's readers know how to
// show: every question, request message and transcript entry kind written
// up to it. Content added later sets its Needs to the version that brought
// it and keeps a plain-words Text, so a reader built before it shows that
// text with a note that a newer app shows it properly, instead of showing
// it wrong or not at all. Raise it with each such addition.
const ContentVersion = 1
