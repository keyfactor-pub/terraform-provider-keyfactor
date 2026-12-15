package keyfactor

import (
	"testing"

	v1 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v1"
)

// TestUnitPAMProviderTypeResponseToState_NilDataType is a regression test for
// DataType being mapped straight through GetDataType(), which collapses a nil
// pointer (server omitted the field) to the enum zero value (0) -- a
// misleading concrete value, since 0 is itself a meaningful
// CSSCMSDataModelEnumsPamParameterDataType. DisplayName and InstanceLevel on
// the same struct already null-check their pointer/nullable SDK types;
// DataType must do the same.
//
// Ported from #201 (d8d3b0e). Lives in its own file so the existing
// resource_keyfactor_pam_provider_type_unit_test.go is untouched.
func TestUnitPAMProviderTypeResponseToState_NilDataType(t *testing.T) {
	typeID := "abcd-5678"
	paramID := int32(33)

	param := v1.PAMProviderTypeParameterResponse{
		Id:       &paramID,
		DataType: nil, // server omitted DataType
	}
	param.Name.Set(strPtr("Host"))

	resp := &v1.PAMProviderTypeResponse{
		Id:         &typeID,
		Parameters: []v1.PAMProviderTypeParameterResponse{param},
	}
	resp.Name.Set(strPtr("tf-unit-pamtype-nil-datatype"))

	state := pamProviderTypeResponseToState(resp)

	if len(state.Parameters) != 1 {
		t.Fatalf("expected 1 parameter, got %d", len(state.Parameters))
	}
	p := state.Parameters[0]

	if !p.DataType.Null {
		t.Errorf("DataType: expected Null=true when server omits DataType, got Null=%v Value=%v",
			p.DataType.Null, p.DataType.Value)
	}
}

// A present DataType -- including the enum zero value, which is a real data
// type and must not be confused with "omitted" -- round-trips as a concrete,
// non-null value.
func TestUnitPAMProviderTypeResponseToState_PresentDataTypeIsConcrete(t *testing.T) {
	typeID := "abcd-9012"
	for _, raw := range []int32{0, 1, 2} {
		dt := v1.CSSCMSDataModelEnumsPamParameterDataType(raw)
		paramID := int32(44)
		param := v1.PAMProviderTypeParameterResponse{Id: &paramID, DataType: &dt}
		param.Name.Set(strPtr("Host"))
		resp := &v1.PAMProviderTypeResponse{
			Id:         &typeID,
			Parameters: []v1.PAMProviderTypeParameterResponse{param},
		}
		resp.Name.Set(strPtr("tf-unit-pamtype-present-datatype"))

		state := pamProviderTypeResponseToState(resp)
		if len(state.Parameters) != 1 {
			t.Fatalf("raw=%d: expected 1 parameter, got %d", raw, len(state.Parameters))
		}
		got := state.Parameters[0].DataType
		if got.Null || got.Unknown || got.Value != int64(raw) {
			t.Errorf("raw=%d: expected concrete Value=%d, got Null=%v Unknown=%v Value=%d",
				raw, raw, got.Null, got.Unknown, got.Value)
		}
	}
}
