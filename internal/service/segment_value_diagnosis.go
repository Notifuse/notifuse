package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/lib/pq"
)

// segmentDiagnosisTimeout bounds the diagnosis of a failed segment query. Past it, the error
// carries the database's message alone.
const segmentDiagnosisTimeout = 5 * time.Second

// segmentDiagnosisDB is what the diagnosis reads contacts through.
type segmentDiagnosisDB interface {
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

// segmentValueCandidate is a filter of a segment that casts a custom JSON value directly, and so
// can raise on a contact's value.
type segmentValueCandidate struct {
	column    string
	path      []string
	valueType string
	// company: the column is one of the contact's companies' (alias co), read through its links.
	company bool
}

// field is the candidate's column and path, joined with dots.
func (c segmentValueCandidate) field() string {
	return c.reported() + "." + strings.Join(c.path, ".")
}

// reported is the column as the error names it: company.<column> for a company's.
func (c segmentValueCandidate) reported() string {
	if c.company {
		return "company." + strings.TrimPrefix(c.column, "co.")
	}
	return c.column
}

// segmentValueCandidates lists, in tree order, the contact filters compiled with castDirectly: a
// custom JSON column compared as a number or a date, relative-day operators, array-index paths and
// the whole column included. Existence checks and in_array cast nothing. A column and path read
// as the same type twice is listed once.
func segmentValueCandidates(qb *QueryBuilder, tree *domain.TreeNode) []segmentValueCandidate {
	var candidates []segmentValueCandidate
	seen := map[string]bool{}
	var walk func(node *domain.TreeNode)
	walk = func(node *domain.TreeNode) {
		if node == nil {
			return
		}
		if node.Branch != nil {
			for _, child := range node.Branch.Leaves {
				walk(child)
			}
		}
		leaf := node.Leaf
		if leaf == nil {
			return
		}
		fields := qb.allowedFields
		var filters []*domain.DimensionFilter
		company := false
		switch {
		case leaf.Source == "contacts" && leaf.Contact != nil:
			filters = leaf.Contact.Filters
		case leaf.Source == domain.CompaniesLeafSource && leaf.Company != nil:
			filters, fields, company = leaf.Company.Filters, qb.companyFields, true
		default:
			return
		}
		for _, filter := range filters {
			if filter == nil {
				continue
			}
			cfg, ok := fields[filter.FieldName]
			if !ok || cfg.fieldType != "json" {
				continue
			}
			switch filter.Operator {
			case "is_set", "is_not_set", "in_array":
				continue
			}
			var valueType string
			switch filter.FieldType {
			case "time":
				valueType = domain.SegmentValueTypeDate
			case "number":
				valueType = domain.SegmentValueTypeNumber
			default:
				continue
			}
			candidate := segmentValueCandidate{column: cfg.dbColumn, path: append([]string{}, filter.JSONPath...), valueType: valueType, company: company}
			key := valueType + ":" + candidate.field()
			if seen[key] {
				continue
			}
			seen[key] = true
			candidates = append(candidates, candidate)
		}
	}
	walk(tree)
	return candidates
}

// segmentValueTypeOfCode is the type a conversion error code comes from: the date codes from a
// timestamptz cast, the others from a numeric one.
func segmentValueTypeOfCode(code pq.ErrorCode) string {
	switch code {
	case "22007", "22008":
		return domain.SegmentValueTypeDate
	case "22P02", "22003":
		return domain.SegmentValueTypeNumber
	}
	return ""
}

// quotedValue is the value PostgreSQL quotes in a conversion error, such as
// `date/time field value out of range: "2026-02-30"`: the text between the first `: "` and the
// last `"`. ok is false when the message quotes nothing (a numeric overflow does not).
func quotedValue(message string) (string, bool) {
	start := strings.Index(message, `: "`)
	if start < 0 {
		return "", false
	}
	end := strings.LastIndex(message, `"`)
	if end < start+3 {
		return "", false
	}
	return message[start+3 : end], true
}

// diagnoseSegmentValue finds which contact value made a segment query raise cause, a conversion
// error, by looking for a value of a direct-cast JSON filter that does not convert. contactIDs
// limits the search to the contacts the failing query read (a build batch, the queue's contact);
// none searches every contact.
//
// It returns nil when the tree casts no custom JSON value as the type the error comes from: the
// error is then not about a contact value. With a culprit, the error names it; without one, or
// when a query fails (the context's deadline included), it carries the database's message alone,
// and the column, path and type only when a single filter could have raised.
//
// Each filter is read as its compiled query reads it (buildJSONPath, jsonValueText), with the
// whole column limited to objects as guardWholeColumnCast does. When the message quotes the value,
// every filter is first searched for that very value, so that the contact named is the one that
// raised; then for any value that does not convert. No ORDER BY: any culprit will do. It runs only
// once a query has failed.
func diagnoseSegmentValue(ctx context.Context, db segmentDiagnosisDB, tree *domain.TreeNode, cause *pq.Error, contactIDs []string) *domain.SegmentValueError {
	if cause == nil {
		return nil
	}
	qb := NewQueryBuilder()
	causeType := segmentValueTypeOfCode(cause.Code)
	var candidates []segmentValueCandidate
	for _, candidate := range segmentValueCandidates(qb, tree) {
		if candidate.valueType == causeType {
			candidates = append(candidates, candidate)
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	causeOnly := &domain.SegmentValueError{Cause: cause.Message}
	if len(candidates) == 1 {
		causeOnly.Column = candidates[0].reported()
		causeOnly.Path = append([]string{}, candidates[0].path...)
		causeOnly.Type = candidates[0].valueType
	}

	value, quoted := quotedValue(cause.Message)
	passes := []bool{false}
	if quoted {
		passes = []bool{true, false}
	}
	for _, matchValue := range passes {
		for _, candidate := range candidates {
			query, args := segmentDiagnosisQuery(qb, candidate, matchValue, value, contactIDs)
			var contactID, email, held string
			err := db.QueryRowContext(ctx, query, args...).Scan(&contactID, &email, &held)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return causeOnly
			}
			return &domain.SegmentValueError{
				Column:    candidate.reported(),
				Path:      append([]string{}, candidate.path...),
				Type:      candidate.valueType,
				ContactID: contactID,
				Email:     email,
				Value:     domain.TruncateSegmentValue(held),
				Cause:     cause.Message,
			}
		}
	}
	return causeOnly
}

// segmentDiagnosisQuery reads one contact holding, for candidate, a value that does not convert to
// its type: that value when matchValue is set, any one otherwise. It returns the contact's id, its
// email and the value.
func segmentDiagnosisQuery(qb *QueryBuilder, candidate segmentValueCandidate, matchValue bool, value string, contactIDs []string) (string, []interface{}) {
	text := jsonValueText(qb.buildJSONPath(candidate.column, candidate.path))
	pgType := "numeric"
	if candidate.valueType == domain.SegmentValueTypeDate {
		pgType = "timestamptz"
	}
	conditions := []string{
		text + " IS NOT NULL",
		fmt.Sprintf("NOT pg_input_is_valid(%s, '%s')", text, pgType),
	}
	if len(candidate.path) == 0 {
		conditions = append(conditions, fmt.Sprintf("jsonb_typeof(%s) = 'object'", candidate.column))
	}
	var args []interface{}
	if matchValue {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf("%s = $%d", text, len(args)))
	}
	idColumn := "id"
	if candidate.company {
		idColumn = "contacts.id"
		conditions = append(conditions, "co.deleting_at IS NULL")
	}
	if len(contactIDs) > 0 {
		args = append(args, pq.Array(contactIDs))
		conditions = append(conditions, fmt.Sprintf("%s = ANY($%d::uuid[])", idColumn, len(args)))
	}
	if candidate.company {
		// A company value is read through the contact's links: the contact named is one linked
		// to a company holding it.
		return fmt.Sprintf("SELECT contacts.id::text, contacts.email, %s FROM contacts JOIN contact_companies cc ON cc.contact_id = contacts.id JOIN companies co ON co.id = cc.company_id WHERE %s LIMIT 1", text, strings.Join(conditions, " AND ")), args
	}
	return fmt.Sprintf("SELECT id::text, email, %s FROM contacts WHERE %s LIMIT 1", text, strings.Join(conditions, " AND ")), args
}
