import CommonCrypto
import Foundation
import SwiftParser
import SwiftSyntax

/// Analyzes Swift source using swift-syntax AST.
public struct SwiftAnalyzer {
  let source: String
  let tree: SourceFileSyntax

  public init(source: String) {
    self.source = source
    self.tree = Parser.parse(source: source)
  }

  public func analyze() -> ParseResult {
    let helper = SourceTextHelper(source: source)

    let importCollector = ImportCollector()
    importCollector.walk(tree)

    let memberExtractor = MemberSourceExtractor(helper: helper)
    memberExtractor.walk(tree)

    let previewExtractor = PreviewExtractor(helper: helper)
    previewExtractor.walk(tree)

    let skeletonHash = computeSkeletonHash(
      source: source,
      bodyRanges: memberExtractor.bodyRanges + previewExtractor.bodyRanges
    )

    return ParseResult.with {
      $0.memberSources = memberExtractor.memberSources
      $0.imports = importCollector.imports
      $0.previews = previewExtractor.previews
      $0.skeletonHash = skeletonHash
      $0.typeAccessLevels = memberExtractor.typeAccessLevels
      $0.unreadLine = Int32(firstErrorLine(helper))
    }
  }

  /// The parser never fails. It skips code that it does not understand, which is not only code with
  /// a mistake, but also syntax that is newer than the swift-syntax of this package.
  private func firstErrorLine(_ helper: SourceTextHelper) -> Int {
    var node = Syntax(tree)
    guard node.hasError else { return 0 }
    while let child = node.children(viewMode: .all).first(where: \.hasError) { node = child }
    return helper.lineNumber(at: node.positionAfterSkippingLeadingTrivia)
  }

  // MARK: - Skeleton Hash

  /// Computes SHA-256 from the token stream with body regions and trivia stripped out.
  /// Body regions are those of the members that a thunk can replace, and #Preview block bodies.
  /// Trivia (comments, whitespace) is excluded so that formatting-only changes
  /// do not alter the hash.
  private func computeSkeletonHash(
    source: String,
    bodyRanges: [Range<String.Index>]
  ) -> String {
    // Convert bodyRanges to UTF-8 offset ranges for fast comparison with token positions.
    let utf8View = source.utf8
    let excludedRanges =
      bodyRanges
      .map {
        utf8View.distance(
          from: utf8View.startIndex, to: $0.lowerBound)..<utf8View.distance(
            from: utf8View.startIndex, to: $0.upperBound)
      }
      .sorted { $0.lowerBound < $1.lowerBound }

    var skeleton = ""
    for token in tree.tokens(viewMode: .sourceAccurate) {
      let tokenStart = token.positionAfterSkippingLeadingTrivia.utf8Offset
      let tokenEnd = token.endPositionBeforeTrailingTrivia.utf8Offset
      // Skip tokens that fall inside a body range.
      if excludedRanges.contains(where: { $0.lowerBound <= tokenStart && tokenEnd <= $0.upperBound }
      ) {
        continue
      }
      skeleton += token.text
    }

    return sha256(skeleton)
  }

  private func sha256(_ string: String) -> String {
    let data = Array(string.utf8)
    return commonCryptoSHA256(data)
  }
}

// MARK: - SHA-256 via CommonCrypto

private func commonCryptoSHA256(_ data: [UInt8]) -> String {
  var digest = [UInt8](repeating: 0, count: Int(CC_SHA256_DIGEST_LENGTH))
  _ = data.withUnsafeBufferPointer { bufferPointer in
    CC_SHA256(bufferPointer.baseAddress, CC_LONG(data.count), &digest)
  }
  return digest.map { String(format: "%02x", $0) }.joined()
}
