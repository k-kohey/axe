import SwiftSyntax

/// Collects import declarations from Swift source, excluding SwiftUI.
///
/// Imports inside `#if` blocks keep their conditions. Thunks are compiled for the same
/// platform and with the same compilation conditions as the module they replace code in, so
/// the compiler picks the same branch it picked for the original file.
final class ImportCollector: SyntaxVisitor {
  private(set) var imports: [String] = []

  init() {
    super.init(viewMode: .sourceAccurate)
  }

  override func visit(_ node: IfConfigDeclSyntax) -> SyntaxVisitorContinueKind {
    if let block = conditionalImports(in: node) {
      imports.append(block)
    }
    return .skipChildren
  }

  override func visit(_ node: ImportDeclSyntax) -> SyntaxVisitorContinueKind {
    if let text = importText(node) {
      imports.append(text)
    }
    return .skipChildren
  }

  /// Reproduces an `#if` block with everything but its imports removed, or nil if it has none.
  /// Clauses without imports are kept: dropping one would change when later clauses apply.
  private func conditionalImports(in node: IfConfigDeclSyntax) -> String? {
    var lines: [String] = []
    var hasImport = false

    for clause in node.clauses {
      let condition = clause.condition.map { " \($0.trimmedDescription)" } ?? ""
      lines.append(clause.poundKeyword.text + condition)

      guard case .statements(let statements) = clause.elements else { continue }
      for statement in statements {
        let text: String?
        if let importDecl = statement.item.as(ImportDeclSyntax.self) {
          text = importText(importDecl)
        } else if let nested = statement.item.as(IfConfigDeclSyntax.self) {
          text = conditionalImports(in: nested)
        } else {
          text = nil
        }
        if let text {
          lines.append(text)
          hasImport = true
        }
      }
    }

    guard hasImport else { return nil }
    lines.append("#endif")
    return lines.joined(separator: "\n")
  }

  /// Source text of an import, or nil for SwiftUI, which every thunk imports itself.
  private func importText(_ node: ImportDeclSyntax) -> String? {
    let moduleName = node.path.map { $0.name.text }.joined(separator: ".")
    return moduleName == "SwiftUI" ? nil : node.trimmedDescription
  }
}
