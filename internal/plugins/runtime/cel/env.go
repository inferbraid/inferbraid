package celcarrier

import (
	"fmt"
	"strconv"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const EnvironmentVersion = plugin.CELEnvironmentVersion

// CostBudget is the fixed CEL cost limit for one stage evaluation.
const CostBudget uint64 = 100_000

func envForStage(stage string) (*cel.Env, *cel.Type, error) {
	opts := []cel.EnvOption{hasFn(), toDoubleFn()}
	switch stage {
	case plugin.StageMatch:
		opts = append(opts,
			cel.Variable("attrs", cel.MapType(cel.StringType, cel.StringType)),
			cel.Variable("candidate_ids", cel.ListType(cel.StringType)),
			cel.Variable("route_key", cel.StringType),
		)
		env, err := cel.NewEnv(opts...)
		return env, cel.ListType(cel.StringType), err
	case plugin.StageFilter:
		opts = append(opts,
			cel.Variable("attrs", cel.MapType(cel.StringType, cel.StringType)),
			cel.Variable("candidate", cel.MapType(cel.StringType, cel.StringType)),
			cel.Variable("candidate_id", cel.StringType),
		)
		env, err := cel.NewEnv(opts...)
		return env, cel.BoolType, err
	case plugin.StageScore:
		opts = append(opts,
			cel.Variable("candidate", cel.MapType(cel.StringType, cel.StringType)),
			cel.Variable("candidate_id", cel.StringType),
			cel.Variable("pool_id", cel.StringType),
			cel.Variable("attrs", cel.MapType(cel.StringType, cel.StringType)),
		)
		env, err := cel.NewEnv(opts...)
		return env, cel.DoubleType, err
	default:
		return nil, nil, fmt.Errorf("celcarrier: unsupported stage %q for %s", stage, EnvironmentVersion)
	}
}

func hasFn() cel.EnvOption {
	return cel.Function("hasAttr",
		cel.Overload("has_attr", []*cel.Type{cel.MapType(cel.StringType, cel.StringType), cel.StringType}, cel.BoolType,
			cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
				m, ok := lhs.Value().(map[string]string)
				if !ok {
					return types.NewErr("hasAttr expected map")
				}
				key, ok := rhs.Value().(string)
				if !ok {
					return types.NewErr("hasAttr expected string key")
				}
				_, exists := m[key]
				return types.Bool(exists)
			}),
		),
	)
}

func toDoubleFn() cel.EnvOption {
	return cel.Function("parseDouble",
		cel.Overload("parse_double_string", []*cel.Type{cel.StringType}, cel.DoubleType,
			cel.UnaryBinding(func(value ref.Val) ref.Val {
				s, ok := value.Value().(string)
				if !ok {
					return types.NewErr("parseDouble expected string")
				}
				f, err := strconv.ParseFloat(s, 64)
				if err != nil {
					return types.NewErr("parseDouble parse failed")
				}
				return types.Double(f)
			}),
		),
	)
}
