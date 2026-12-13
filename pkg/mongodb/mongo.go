package mongodb

type Operator = string

const (
	And    Operator = "$and"
	Or     Operator = "$or"
	Exists Operator = "$exists"
	All    Operator = "$all"
	In     Operator = "$in"
	Set    Operator = "$set"
	Unset  Operator = "$unset"
	Match  Operator = "$match"
	Filter Operator = "$filter"
	Cond   Operator = "$cond"
)

// IDKey is the name of the primary key field of a MongoDB document.
const IDKey = "_id"
