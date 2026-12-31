import HogeC
import SwiftUI

// watch_test.go replaces the color and inserts stored properties before body.
public struct FugaView: View {
    public init() {}

    public var body: some View {
        Color(red: 0, green: 1, blue: 0)
            .opacity(hoge_opacity())
    }
}
