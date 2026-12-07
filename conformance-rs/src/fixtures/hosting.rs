//! Exact-instance hosting observations and lifecycle outcomes.
//! Contract: protocol/adapters/hosting.md section 4.

use super::{object, same_present, schema_id, string};
use crate::json::Json;
use crate::schemas::Schemas;

fn exchange<'a>(
    input: &'a Json,
    schemas: &Schemas,
    version: &str,
    operation: &str,
) -> Result<(&'a Json, &'a Json), String> {
    let (input_key, output_key) = if operation == "reboot" {
        ("reboot_input", "reboot_output")
    } else {
        ("hosting_input", "hosting_output")
    };
    let request = input.get(input_key).ok_or("missing hosting request")?;
    let result = input.get(output_key).ok_or("missing hosting result")?;
    for (kind, value) in [("input", request), ("output", result)] {
        let name = format!("instance-{operation}-{kind}");
        if !schemas.valid(&schema_id(version, "hosting", &name), value) {
            return Err(format!("hosting {name} does not match schema"));
        }
    }
    Ok((request, result))
}

pub fn transition(
    input: &Json,
    schemas: &Schemas,
    version: &str,
    operation: &str,
    completed_state: &str,
) -> Result<Json, String> {
    if operation != "reboot" && input.str("action") != Some(operation) {
        return Err(format!("missing or mismatched hosting {operation} action"));
    }
    let (request, result) = exchange(input, schemas, version, operation)?;
    let bound = same_present(request.get("instance_ref"), result.get("instance_ref"));
    let outcome = result.str("outcome");
    let completed =
        bound && outcome == Some("completed") && result.str("state") == Some(completed_state);
    let unknown = outcome == Some("outcome_unknown");

    Ok(object(vec![
        ("schemas_valid", Json::Bool(true)),
        ("target_bound", Json::Bool(bound)),
        ("completion_confirmed", Json::Bool(completed)),
        ("unknown_requires_inspection", Json::Bool(unknown)),
        ("result_requires_inspection", Json::Bool(!bound || unknown)),
    ]))
}

pub fn inspect(input: &Json, schemas: &Schemas, version: &str) -> Result<Json, String> {
    let (request, result) = exchange(input, schemas, version, "inspect")?;
    let bound = same_present(request.get("instance_ref"), result.get("instance_ref"));
    let state = result
        .str("state")
        .ok_or("missing observed hosting state")?;

    Ok(object(vec![
        ("schemas_valid", Json::Bool(true)),
        ("target_bound", Json::Bool(bound)),
        ("observed_state", string(state)),
        ("unknown_not_active", Json::Bool(state == "unknown")),
        (
            "safe_to_treat_as_active",
            Json::Bool(bound && state == "active"),
        ),
        // This capability describes an observation and has no mutation step.
        ("inspection_read_only", Json::Bool(true)),
    ]))
}
