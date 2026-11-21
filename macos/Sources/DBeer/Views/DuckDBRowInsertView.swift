import SwiftUI

struct DuckDBRowInsertView: View {
    let close: () -> Void
    let add: (String, String) -> Bool
    private var key = SwiftUI.State(initialValue: "")
    private var value = SwiftUI.State(initialValue: "")
    private var refused = SwiftUI.State(initialValue: false)

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Insert DuckDB Row").font(.headline)
            TextField("Primary key", text: key.projectedValue)
            TextField("Value (blank for NULL)", text: value.projectedValue)
            if refused.wrappedValue {
                Text("The row could not be added. Check the pending changes and primary key.")
                    .foregroundStyle(.red)
            }
            HStack {
                Spacer()
                Button("Cancel", action: close).keyboardShortcut(.cancelAction)
                Button("Add Pending Row") {
                    if add(key.wrappedValue, value.wrappedValue) { close() }
                    else { refused.wrappedValue = true }
                }.keyboardShortcut(.defaultAction)
                    .disabled(Int64(key.wrappedValue) == nil ||
                        (!value.wrappedValue.isEmpty && Int64(value.wrappedValue) == nil))
            }
        }.padding(20).frame(width: 370)
    }
}
