# context-display Specification

## Purpose

Surfaces verified model capacity in Open WebUI where the API can display it (an empty model description or managed control help text), preserves existing text, and reports honestly which capacity display is possible and which needs the native numeric context meter.

## Requirements

### Requirement: Fill only an empty model description with capacity text
When `features.context_description_if_empty` is enabled, the worker SHALL fill `meta.description` only when the saved description is absent, null or whitespace-only, using `Context <context> tokens · Max output <max_output> tokens` with only the known parts. It SHALL preserve existing descriptions, omit unknown values, and apply the same ownership and manual-edit rules as controls.

#### Scenario: Empty description gets capacity text
- **WHEN** a model has verified context 1,048,576 and max output 393,216 and its saved `meta.description` is absent or blank
- **THEN** `meta.description` is set to `Context 1,048,576 tokens · Max output 393,216 tokens`

#### Scenario: Existing description is kept
- **WHEN** the model's saved `meta.description` is `My custom description`
- **THEN** the worker leaves it unchanged and, when a managed control exists, places the limit text in the control's `description` help text instead

#### Scenario: Only context is known
- **WHEN** only context (1,000,000) is known and output is unknown
- **THEN** the generated text is `Context 1,000,000 tokens` with no output placeholder

#### Scenario: Operator edits generated description
- **WHEN** the saved description differs from the last worker-applied generated text
- **THEN** the worker preserves the operator's text and records a conflict

### Requirement: Show capacity in managed control help text when a description exists
When `features.context_help_on_managed_controls` is enabled and the worker manages `catalogThinking`, it SHALL put the short capacity text in that control's `description` only when the model description is already populated or description writes are disabled. Otherwise it SHALL keep the limit in SQLite and report that no display field was available.

#### Scenario: Capacity appears in control help text
- **WHEN** an existing model description is non-empty and the worker manages `params.model_controls.catalogThinking`
- **THEN** the generated control includes a `description` containing the verified capacity text, and `meta.description` remains unchanged

#### Scenario: No description and no managed control
- **WHEN** a model has no reasoning control to generate and its description is already populated
- **THEN** the worker retains the limit in SQLite and reports that no context display field was updated, without modifying the description

### Requirement: Distinguish native context meter from description text
The worker SHALL treat the native context meter as available only when the live model row exposes `context_length` at top level (or `openai.context_length` on Open WebUI v0.14.0/v0.14.1). It SHALL NOT write `meta.context_length` or claim a description populates the meter, and with `features.require_native_context_display: true` SHALL report a model `partial` when that value is missing.

#### Scenario: OpenRouter reports native context_length
- **WHEN** the live OpenRouter row has top-level `context_length`
- **THEN** the worker reports the native meter as available and still does not write `meta.context_length`

#### Scenario: Provider uses a different context field
- **WHEN** a provider row lacks top-level `context_length`, for example DeepSeek's `context_window` or OpenCode's `limit.context`
- **THEN** the worker reports the native meter as missing and the model as partial, and still follows the description/help-text flags

#### Scenario: Native meter required but only description available
- **WHEN** `features.require_native_context_display: true` and only a text description can be written
- **THEN** the run reports the model as `partial` even when the menu was saved successfully

#### Scenario: Description text does not populate the meter
- **WHEN** the worker writes `meta.description` with the capacity text
- **THEN** the report still records the native meter as missing unless the live model row itself exposes `context_length`

### Requirement: Context display is strictly opt-in and reversible
Context description and help-text writes SHALL be controlled by `features.context_description_if_empty` and `features.context_help_on_managed_controls`, SHALL never modify unrelated meta fields, and SHALL record the original presence and value so generated text can be withdrawn only while unchanged.

#### Scenario: Description feature disabled
- **WHEN** `features.context_description_if_empty` is false and a model has no description
- **THEN** the worker does not write `meta.description` and reports the limit only in its own report and SQLite evidence

#### Scenario: Generated description is unchanged before withdrawal
- **WHEN** the provider no longer supplies a description override and the saved description still equals the worker-generated text
- **THEN** the worker may restore the original absence/value (only after the installed release's fallback behavior is verified) and records verification
