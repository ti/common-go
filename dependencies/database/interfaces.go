package database

import "context"

// PageQuerier is an optional interface that Database implementations can satisfy
// to support page queries without central dispatch modification.
//
// The result parameter will always be a *PageQueryResponse[T] where T is the
// element type chosen by the caller. Implementers must perform a type assertion
// (e.g. result.(*PageQueryResponse[MyModel])) to populate it. A type mismatch
// between the caller's T and the implementer's assertion will cause a runtime panic.
type PageQuerier interface {
	DoPageQuery(ctx context.Context, table string, in *PageQueryRequest, result any) error
}

// StreamQuerier is an optional interface that Database implementations can satisfy
// to support stream queries without central dispatch modification.
//
// The result parameter will always be a *StreamResponse[T] where T is the
// element type chosen by the caller. Implementers must perform a type assertion
// (e.g. result.(*StreamResponse[MyModel])) to populate it. A type mismatch
// between the caller's T and the implementer's assertion will cause a runtime panic.
type StreamQuerier interface {
	DoStreamQuery(ctx context.Context, table string, in *StreamQueryRequest, result any) error
}

// PartOfRecord is implemented by the type of a record that has only some of the
// fields of its table, and says that nobody asks for the others:
//
//	// DocumentTitle is what a list of documents shows.
//	type DocumentTitle struct {
//		ID    string `json:"id"`
//		Title string `json:"title"`
//	}
//
//	func (DocumentTitle) PartOfRecord() {}
//
//	var titles []*DocumentTitle
//	err := db.Find(ctx, "documents", nil, []string{"title"}, 100, &titles)
//
// The fields of the type have the same values as without the method. The
// difference is what is read for them: a document store sends whole records, and
// what the type has no field for is thrown away when it has arrived. With the
// method Find, FindOne, FindRows and FindAfter ask for the fields of the type
// only. SQL reads no other columns anyway, and page and stream queries have a
// Select for it. A type that embeds one with the method has it too: all of its own
// fields are read.
type PartOfRecord interface {
	// PartOfRecord does nothing.
	PartOfRecord()
}
