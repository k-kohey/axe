---
name: ui-review
description: Capture a SwiftUI preview and review its UI/UX quality. Checks layout, spacing, HIG compliance, accessibility, and visual consistency. Use when the user asks for UI feedback or wants a design review of a View.
argument-hint: <file.swift> [--preview <title|index>] [--expr <swift expression>]
allowed-tools: Bash(axe *), Bash(cat *), Read, Glob, Grep
---

# SwiftUI UI/UX Review

Capture a preview screenshot and perform a comprehensive UI/UX review.

## Steps

### 1. Capture the preview

Resolve `$ARGUMENTS` to a `.swift` file path. `$ARGUMENTS` may contain only a View name (e.g. `ContentView`), so use Glob to find the actual path (e.g. `TodoApp/ContentView.swift`).

```bash
axe preview <path/to/File.swift> > <output.png>
```

It captures as soon as the screen stops changing, after 3 seconds at the latest. If the View needs longer, for example because it loads data, use `axe preview report <path/to/File.swift> --fresh=false --output <output.png>`, which waits 10 seconds (`--wait`).

If the file has multiple `#Preview` blocks, select one with `--preview <title|index>`. To review all of them, use `axe preview report` with a directory as `--output`.

If the file has no `#Preview`, do not add one just for the review. Pass a Swift expression that creates the View instead:

```bash
axe preview <path/to/File.swift> --expr 'HogeView(title: "a", isOn: .constant(true))' > <output.png>
```

Read the View's initializer first, and use realistic sample values, because they are part of what you review. Provide every environment object that the View reads, for example with `.environmentObject(...)`, or the preview crashes. To review another state, such as a long text or an empty list, capture again with other arguments. If the state needs taps or typed text, use the skill `live-preview`.

Read the captured image with the Read tool.

### 2. Read the source code

Read the SwiftUI source file (resolved in the previous step) to understand the implementation alongside the visual output.

### 3. Review the UI

Evaluate the preview image and source code against these criteria:

#### Layout & Spacing
- Consistent padding and margins
- Proper alignment of elements
- No clipped or overflowing content
- Appropriate use of spacing between elements

#### Typography
- Readable font sizes (minimum 11pt for body text)
- Proper font weight hierarchy (title > headline > body)
- Text truncation handled gracefully

#### Color & Contrast
- Sufficient contrast ratios for text readability
- Consistent color usage across elements
- Check source code for semantic colors (`.foregroundStyle` / `.background`) vs hardcoded values for Dark Mode support

#### Apple HIG Compliance
- Standard navigation patterns
- Appropriate use of system components
- Touch target sizes (minimum 44x44pt)
- Safe area handling

#### Accessibility (source code check)
- Dynamic Type support (look for fixed font sizes vs `.font(.body)` etc.)
- VoiceOver considerations (`.accessibilityLabel`, `.accessibilityHint`)
- Color-only information indicators (should have alternative cues)

### 4. Report findings

Present findings organized by severity:
1. **Issues**: Problems that should be fixed (layout bugs, readability issues, HIG violations)
2. **Suggestions**: Improvements that would enhance quality
3. **Good**: Aspects that are well-implemented

For each finding, reference the specific line in the source code and suggest a concrete fix.

## Prerequisites

Run this if the command fails because `axe` is not found::

```bash
curl -fsSL https://raw.githubusercontent.com/k-kohey/axe/main/install.sh | sh
```
