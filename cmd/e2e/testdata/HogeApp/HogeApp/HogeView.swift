import HogeC
import HogeUI
import SwiftUI

#if canImport(MapKit)
import MapKit
#endif

// watch_test.go replaces the color and inserts stored properties before body.
struct HogeView: View {
    var body: some View {
        VStack(spacing: 0) {
            Color(red: 0, green: 0, blue: 1)
                .opacity(hoge_opacity())
            FugaView()
        }
        .ignoresSafeArea()
    }

    @ViewBuilder
    func label(for counter: HogeCounter) -> some View {
        if counter.count > 0 {
            Text("\(counter.count)")
        } else {
            Image(systemName: "tray")
        }
    }
}

// The declarations below, the conditional import and label(for:) are valid code that hot reload
// once failed to compile. One of them was enough to turn hot reload off for the whole preview.

struct HogeCounter {
    var count = 0

    mutating func increment() {
        count += 1
    }
}

extension Array where Element == Int {
    var hogeTotal: Int {
        reduce(0, +)
    }
}

struct HogePlace {
    var region: MKCoordinateRegion {
        MKCoordinateRegion(
            center: CLLocationCoordinate2D(latitude: 0, longitude: 0),
            latitudinalMeters: 1000,
            longitudinalMeters: 1000
        )
    }
}

#Preview {
    HogeView()
}
