import SwiftSyntax

/// Extracts `#Preview` blocks from Swift source.
final class PreviewExtractor: SyntaxVisitor {
  let helper: SourceTextHelper

  private(set) var previews: [PreviewBlock] = []
  /// Byte ranges of preview body regions to exclude from skeleton hash.
  private(set) var bodyRanges: [Range<String.Index>] = []

  init(helper: SourceTextHelper) {
    self.helper = helper
    super.init(viewMode: .sourceAccurate)
  }

  override func visit(_ node: MacroExpansionExprSyntax) -> SyntaxVisitorContinueKind {
    guard node.macroName.text == "Preview" else { return .skipChildren }
    return handlePreviewMacro(node)
  }

  override func visit(_ node: MacroExpansionDeclSyntax) -> SyntaxVisitorContinueKind {
    guard node.macroName.text == "Preview" else { return .skipChildren }
    return handlePreviewMacro(node)
  }

  private func handlePreviewMacro(
    _ node: some FreestandingMacroExpansionSyntax
  ) -> SyntaxVisitorContinueKind {
    var title = ""
    if let firstArg = node.arguments.first, firstArg.label == nil,
      let literal = firstArg.expression.as(StringLiteralExprSyntax.self)
    {
      // An interpolated title has no value here, so it keeps its source text.
      title = literal.representedLiteralValue ?? literal.segments.description
    }

    previews.append(
      PreviewBlock.with {
        $0.startLine = Int32(helper.lineNumber(at: node.positionAfterSkippingLeadingTrivia))
        $0.title = title
        $0.source = node.trimmedDescription
      })

    let bodyArgument = node.arguments.first { $0.label?.text == "body" }
    if let body = node.trailingClosure ?? bodyArgument?.expression.as(ClosureExprSyntax.self) {
      bodyRanges.append(helper.innerBodyRange(of: body))
    }

    return .skipChildren
  }
}
