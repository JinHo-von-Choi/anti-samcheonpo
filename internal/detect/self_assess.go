package detect

import "regexp"

// selfAssessRe is a sentence that grades the writer's own work: an admission
// offered for honesty's sake, a list of its shortcomings, a judgment that it
// is not good enough. It says how the writer feels about the result, which a
// reader cannot act on.
var selfAssessRe = regexp.MustCompile(`솔직히|아쉬운 (점|부분)|부족한 (점|부분)이|(완벽|완전)하지 (않|못)|제 (실수|잘못)|(제가|내가) .{0,20}(놓쳤|실수했|잘못했)|개선의 여지|(미흡|부실|엉성|조잡)(하|했|합|한)|만족스럽지 (않|못)|자신(이|은) 없|장담(할 수 없|하지 못|은 못)|` +
	`(?i)\bto be (honest|transparent|upfront)\b|\bhonestly\b|\bI (should|must) (admit|confess)\b|\b(is not|isn't|not) perfect\b|\bmy (mistake|fault)\b|\broom for improvement\b|\bfar from ideal\b`)

// concreteRe is a sentence that names what it is about: a number, a file,
// a command or code. A remaining item or a failure stated that way is a
// fact the reader needs, whatever words carry it.
var concreteRe = regexp.MustCompile("\\d|`|[\\w-]+\\.[A-Za-z]{1,5}\\b|/[\\w.-]+")

// askedForAssessmentRe is a request that asks how good the work is, so a
// judgment of it is the answer.
var askedForAssessmentRe = regexp.MustCompile(`평가|리뷰|검토|한계|문제점|단점|약점|아쉬|부족|솔직|어때|어떤가|괜찮|(?i)\b(review|evaluate|assess|critique|weakness|limitation|honest|how good)\b`)

// selfAssessment reports a sentence that grades the writer's own work with
// nothing concrete in it, when the request did not ask for a judgment.
func selfAssessment(s, request string) bool {
	return selfAssessRe.MatchString(s) && !concreteRe.MatchString(s) && !askedForAssessmentRe.MatchString(request)
}
