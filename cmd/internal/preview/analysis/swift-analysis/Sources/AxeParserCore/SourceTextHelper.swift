import SwiftSyntax

/// Shared utility for text extraction from Swift source.
/// Used by `MemberSourceExtractor` and `PreviewExtractor` to compute
/// body ranges and extract source lines.
struct SourceTextHelper {
  private let source: String
  private let sourceUTF8: String.UTF8View

  init(source: String) {
    self.source = source
    self.sourceUTF8 = source.utf8
  }

  // MARK: - Body Range Extraction

  /// Returns the String.Index range of the inner body (between braces),
  /// excluding the opening and closing brace lines themselves.
  func innerBodyRange(of block: AccessorBlockSyntax) -> Range<String.Index> {
    innerRange(leftBrace: block.leftBrace, rightBrace: block.rightBrace)
  }

  func innerBodyRange(of block: CodeBlockSyntax) -> Range<String.Index> {
    innerRange(leftBrace: block.leftBrace, rightBrace: block.rightBrace)
  }

  func innerBodyRange(of closure: ClosureExprSyntax) -> Range<String.Index> {
    innerRange(leftBrace: closure.leftBrace, rightBrace: closure.rightBrace)
  }

  /// Given left and right brace tokens, return the range of content between them.
  /// For multi-line bodies, returns the inner lines. The brace lines are only included
  /// when they hold code themselves (e.g. `var title: String { switch self {`).
  /// For single-line bodies (braces on same line), returns the content between braces.
  func innerRange(leftBrace: TokenSyntax, rightBrace: TokenSyntax) -> Range<String.Index> {
    let afterLeftBrace = utf8Index(leftBrace.endPositionBeforeTrailingTrivia.utf8Offset)
    let rightBracePos = utf8Index(rightBrace.positionAfterSkippingLeadingTrivia.utf8Offset)

    // Check if braces are on the same line (single-line body).
    var bodyStart = nextLineStart(after: afterLeftBrace)
    var bodyEnd = lineStart(at: rightBracePos)

    if bodyStart >= bodyEnd {
      // Single-line: extract content between { and } (trimming the space after {).
      var start = afterLeftBrace
      while start < rightBracePos && source[start] == " " {
        start = source.index(after: start)
      }
      var end = rightBracePos
      while end > start && source[source.index(before: end)] == " " {
        end = source.index(before: end)
      }
      return start..<end
    }

    if let first = leftBrace.nextToken(viewMode: .sourceAccurate) {
      bodyStart = min(bodyStart, utf8Index(first.positionAfterSkippingLeadingTrivia.utf8Offset))
    }
    if let last = rightBrace.previousToken(viewMode: .sourceAccurate) {
      bodyEnd = max(bodyEnd, utf8Index(last.endPositionBeforeTrailingTrivia.utf8Offset))
    }
    return bodyStart..<bodyEnd
  }

  // MARK: - Index Conversion

  /// Converts a UTF-8 byte offset to a String.Index.
  func utf8Index(_ utf8Offset: Int) -> String.Index {
    sourceUTF8.index(sourceUTF8.startIndex, offsetBy: min(utf8Offset, sourceUTF8.count))
  }

  // MARK: - Line Number

  // Line breaks are searched in UTF-8, because "\r\n" is a single Character that is not "\n".
  private static let lineBreak = UInt8(ascii: "\n")

  /// Returns the 1-based line number for the given source position.
  func lineNumber(at position: AbsolutePosition) -> Int {
    lineNumber(at: utf8Index(position.utf8Offset))
  }

  /// Returns the 1-based line number for the given string index.
  func lineNumber(at index: String.Index) -> Int {
    1 + sourceUTF8[..<index].count(where: { $0 == Self.lineBreak })
  }

  // MARK: - Text Extraction

  /// Extracts the text between the given range, trimming trailing newlines.
  func extractLines(in range: Range<String.Index>) -> String {
    var text = source[range]
    while text.last == "\n" || text.last == "\r\n" {
      text.removeLast()
    }
    return String(text)
  }

  /// Returns the index of the start of the next line after the given index.
  func nextLineStart(after index: String.Index) -> String.Index {
    guard let lineBreak = sourceUTF8[index...].firstIndex(of: Self.lineBreak) else {
      return source.endIndex
    }
    return sourceUTF8.index(after: lineBreak)
  }

  /// Returns the index of the start of the line containing the given index.
  func lineStart(at index: String.Index) -> String.Index {
    guard let lineBreak = sourceUTF8[..<index].lastIndex(of: Self.lineBreak) else {
      return source.startIndex
    }
    return sourceUTF8.index(after: lineBreak)
  }
}
